package trinetra

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// TestBuildDoctorReport: buildDoctorReport must report the discovered-target count and
// collector toggles for a fake Exec/FileSource, without touching the real host.
func TestBuildDoctorReport(t *testing.T) {
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name == "smartctl" {
			return []byte("/dev/sda -d ata # /dev/sda, ATA device\n"), nil
		}
		// docker, sudo, df, ...: simulate "command not available".
		return nil, errNotExist
	}}
	fs := fakeFS{globs: map[string][]string{
		"/sys/class/thermal/thermal_zone*/temp": {"/sys/class/thermal/thermal_zone0/temp"},
	}}
	c := config.Default()

	rep := buildDoctorReport(x, fs, c, nil)

	if rep.TargetsDiscovered < 0 {
		t.Fatalf("bad report: %+v", rep)
	}
	if rep.DockerAccess != "available=false method=" {
		t.Errorf("DockerAccess = %q, want %q", rep.DockerAccess, "available=false method=")
	}
	if !rep.SmartctlAvailable {
		t.Error("SmartctlAvailable = false, want true (fake smartctl --scan succeeded)")
	}
	if rep.ThermalZones != 1 {
		t.Errorf("ThermalZones = %d, want 1", rep.ThermalZones)
	}
	// docker unavailable still yields one "docker (unavailable)" target, and
	// the thermal zone yields a "temp" target, so at least 2 are expected.
	if rep.TargetsDiscovered < 2 {
		t.Errorf("TargetsDiscovered = %d, want >= 2", rep.TargetsDiscovered)
	}
	if !rep.ContainerStatsOn || !rep.NetThroughputOn || !rep.ServicesOn || !rep.ProcessesOn || !rep.SmartAttrsOn {
		t.Errorf("collector toggles = %+v, want all on for config.Default()", rep)
	}
	if rep.StoreStats != "unavailable" {
		t.Errorf("StoreStats = %q, want %q (nil store)", rep.StoreStats, "unavailable")
	}
}

// TestBuildDoctorReportStoreStats asserts a live store's Stats() feed through into.
func TestBuildDoctorReportStoreStats(t *testing.T) {
	store, err := OpenStore("memory", t.TempDir(), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Append(1, MetricSet{"cpu": 1, "mem": 2}); err != nil {
		t.Fatal(err)
	}

	rep := buildDoctorReport(fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errNotExist
	}}, fakeFS{}, config.Default(), store)

	if !strings.Contains(rep.StoreStats, "2 series") {
		t.Errorf("StoreStats = %q, want it to mention 2 series", rep.StoreStats)
	}
}

// TestBuildDoctorReportWarnsOnHighCardinality pins #112: a store whose series count is
// at/above the guardrail threshold produces a StoreWarning, and a healthy store does not.
func TestBuildDoctorReportWarnsOnHighCardinality(t *testing.T) {
	noExec := fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errNotExist }}

	// Healthy: a couple of series, no warning.
	small, _ := OpenStore("memory", t.TempDir(), StoreOptions{})
	defer small.Close()
	_ = small.Append(1, MetricSet{"cpu": 1, "mem": 2})
	if rep := buildDoctorReport(noExec, fakeFS{}, config.Default(), small); rep.StoreWarning != "" {
		t.Errorf("healthy store warned: %q", rep.StoreWarning)
	}

	// Abnormal: at/above the threshold -> warning.
	big, _ := OpenStore("memory", t.TempDir(), StoreOptions{})
	defer big.Close()
	ms := MetricSet{}
	for i := 0; i < seriesCountWarnThreshold; i++ {
		ms["series:"+strconv.Itoa(i)] = float64(i)
	}
	_ = big.Append(1, ms)
	rep := buildDoctorReport(noExec, fakeFS{}, config.Default(), big)
	if rep.StoreWarning == "" || !strings.Contains(rep.StoreWarning, "high series cardinality") {
		t.Errorf("high-cardinality store did not warn: StoreWarning=%q StoreStats=%q", rep.StoreWarning, rep.StoreStats)
	}
}

// TestRenderDoctorReport is the golden test for the print format cmdDoctor has always
// emitted: given a hand-built core.DoctorReport, it pins the exact byte-for-byte output.
func TestRenderDoctorReport(t *testing.T) {
	rep := core.DoctorReport{
		DockerAccess:      "available=true method=socket",
		SmartctlAvailable: true,
		ZpoolAvailable:    true,
		ZFSCollect:        "auto",
		ThermalZones:      2,
		TargetsDiscovered: 5,
		ContainerStatsOn:  true,
		NetThroughputOn:   false,
		ServicesOn:        true,
		ProcessesOn:       false,
		SmartAttrsOn:      true,
		StoreStats:        "3 series, 1.2 MB on disk (raw+1m)",
	}

	var buf bytes.Buffer
	renderDoctorReport(&buf, rep)

	want := "docker: available=true method=socket\n" +
		"smartctl: ok\n" +
		"zpool: ok (collect.zfs=auto)\n" +
		"thermal zones: 2\n" +
		"targets discovered: 5\n" +
		"collectors: container_stats=on net_throughput=off services=on processes=off smart_attrs=on\n" +
		"time-series: 3 series, 1.2 MB on disk (raw+1m)\n"
	if buf.String() != want {
		t.Errorf("renderDoctorReport =\n%s\nwant\n%s", buf.String(), want)
	}
}

// TestRenderDoctorReportUnavailable pins the "smartctl: unavailable" / "time-series:
// unavailable" branches.
func TestRenderDoctorReportUnavailable(t *testing.T) {
	rep := core.DoctorReport{
		DockerAccess: "available=false method=",
		StoreStats:   "unavailable",
	}

	var buf bytes.Buffer
	renderDoctorReport(&buf, rep)

	want := "docker: available=false method=\n" +
		"smartctl: unavailable\n" +
		"zpool: unavailable\n" +
		"thermal zones: 0\n" +
		"targets discovered: 0\n" +
		"collectors: container_stats=off net_throughput=off services=off processes=off smart_attrs=off\n" +
		"time-series: unavailable\n"
	if buf.String() != want {
		t.Errorf("renderDoctorReport =\n%s\nwant\n%s", buf.String(), want)
	}
}

// TestCmdDoctorOutputUnchanged runs the real `doctor` command and checks every line
// renderDoctorReport produces is present with the wording cmdDoctor has always printed.
func TestCmdDoctorOutputUnchanged(t *testing.T) {
	prevIso := doctorIsolationFn
	doctorIsolationFn = func(Exec, *config.Config) (string, []string) { return "", nil }
	t.Cleanup(func() { doctorIsolationFn = prevIso })
	prevPing := doctorPingFn
	doctorPingFn = func() string { return "" }
	t.Cleanup(func() { doctorPingFn = prevPing })
	prevReport := doctorDaemonReportFn
	doctorDaemonReportFn = func() (core.DoctorReport, bool) { return core.DoctorReport{}, false }
	t.Cleanup(func() { doctorDaemonReportFn = prevReport })
	prevOwn := detectOwnContainer
	detectOwnContainer = func() (pluginhost.Own, string) { return pluginhost.Own{}, "Trinetra is not in a container" }
	t.Cleanup(func() { detectOwnContainer = prevOwn })
	dir := t.TempDir()
	cfgPath = filepath.Join(dir, "config.json")
	stateDir = filepath.Join(dir, "state")

	var out bytes.Buffer
	stdout = &out
	if code := Main([]string{"doctor"}); code != 0 {
		t.Fatalf("doctor exit=%d", code)
	}
	got := out.String()
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 17 {
		t.Fatalf("doctor printed %d lines, want 17; got:\n%s", len(lines), got)
	}
	wantPrefixes := []string{
		"docker: available=",
		"smartctl: ",
		"zpool: ",
		"thermal zones: ",
		"targets discovered: ",
		"collectors: container_stats=",
		"plugin control: ",
		"Trinetra's own container: not in a container",
		"plugin docker read: ",
		"plugin docker control: ",
		"plugin docker prune: ",
		"plugin docker compose: ",
		"docker compose plugin: ",
		"plugin audit log: 0 B, 0 rotated files",
		"errors: 0 in the last 24 h, 0 crash reports",
		"  journal: " + filepath.Join(stateDir, "errors") + " does not exist; the daemon creates it at start: sudo systemctl restart trinetra",
		"time-series: ",
	}
	for i, prefix := range wantPrefixes {
		if !strings.HasPrefix(lines[i], prefix) {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], prefix)
		}
	}
}

// TestDoctorInprocAPI asserts inprocAPI.Doctor() (the core.API entry point added by this
// task) delegates to buildDoctorReport and returns no error.
func TestDoctorInprocAPI(t *testing.T) {
	store, err := OpenStore("memory", t.TempDir(), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Append(1, MetricSet{"cpu": 1}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	api := newInprocAPI(func() Snapshot { return Snapshot{} }, func() *config.Config { return cfg }, store, t.TempDir(), nil, nil, &enrollState{})

	rep, err := api.Doctor()
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if !strings.Contains(rep.StoreStats, "1 series") {
		t.Errorf("StoreStats = %q, want it to mention 1 series (live store)", rep.StoreStats)
	}
}

// TestDoctorFileAPI asserts fileAPI.Doctor() opens the configured store
// fresh and reports its stats, mirroring cmdDoctor's own store-open path.
func TestDoctorFileAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	if err := cfg.Set("storage.backend", "memory"); err != nil {
		t.Fatal(err)
	}
	stateDir = dir

	api := newFileAPI(dir, cfg)
	rep, err := api.Doctor()
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if rep.StoreStats == "" {
		t.Error("StoreStats = \"\", want a non-empty value")
	}
}

// TestDoctorFileAPINilStoreDegrades asserts a store that fails to open degrades Doctor() to
// StoreStats "unavailable" rather than returning an error.
func TestDoctorFileAPINilStoreDegrades(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	if err := cfg.Set("storage.backend", "tsfile"); err != nil {
		t.Fatal(err)
	}
	// openConfiguredStore always opens the backend rooted at the package-level stateDir
	// (migrate.go), not a config field -- point that at a regular file.
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir = blocked

	api := newFileAPI(dir, cfg)
	rep, err := api.Doctor()
	if err != nil {
		t.Fatalf("Doctor() error = %v, want nil (degrade instead)", err)
	}
	if rep.StoreStats != "unavailable" {
		t.Errorf("StoreStats = %q, want %q", rep.StoreStats, "unavailable")
	}
}

func TestDoctorPrintsPluginPing(t *testing.T) {
	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", PluginPing: "datagram"})
	if !strings.Contains(buf.String(), "plugin ping: datagram\n") {
		t.Fatalf("%s", buf.String())
	}
	buf.Reset()
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable"})
	if strings.Contains(buf.String(), "plugin ping") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorPingReportsNotPermittedHint(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	if got := doctorPing(); got == "" {
		t.Fatal("empty on linux")
	}
}

func TestDoctorPrintsPluginLogRoots(t *testing.T) {
	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", PluginLogRoots: "/var/log (hidden from plugins)"})
	if !strings.Contains(buf.String(), "plugin log roots: /var/log (hidden from plugins)\n") {
		t.Fatalf("%s", buf.String())
	}
	buf.Reset()
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable"})
	if strings.Contains(buf.String(), "plugin log roots") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorLogRootsLine(t *testing.T) {
	var c config.Config
	_ = c.Set("plugins.log_roots", "/var/log,/srv/app/logs")
	got := doctorLogRoots(&c, string(pluginrt.TierSystemd))
	if !strings.HasPrefix(got, "/var/log, /srv/app/logs") || !strings.Contains(got, "hidden") {
		t.Fatalf("%q", got)
	}
	if got := doctorLogRoots(&c, string(pluginrt.TierNSRoot)); !strings.Contains(got, "not mounted") || strings.Contains(got, "hidden by") {
		t.Fatalf("%q", got)
	}
	if doctorLogRoots(&c, "") != "" {
		t.Fatal("unknown isolation prints nothing")
	}
}

func TestDoctorPluginControlLine(t *testing.T) {
	c := config.Default()
	got := pluginControlLines(c, nil, "runs as root")
	want := []string{"unverified plugins up to high; pushed control refused; deny list: none; daemon runs as root"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	c.Plugins.ControlDeny = []string{"db", "web-*"}
	c.Plugins.AcceptPushedControl = true
	c.Plugins.UnverifiedMaxRisk = "medium"
	got = pluginControlLines(c, []plugin.Installed{
		{ID: "ok", Trust: plugin.TrustVerified, Granted: []manifest.Permission{manifest.PermDockerControl}},
		{ID: "wide", Trust: plugin.TrustUnverified, Granted: []manifest.Permission{manifest.PermMetricsRead, manifest.PermDockerControl}},
	}, "does not run as root")
	want = []string{
		"unverified plugins up to medium; pushed control accepted; deny list: db, web-*; daemon does not run as root",
		"wide holds docker.control (high), above the unverified cap (medium)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestDoctorDockerControlLine(t *testing.T) {
	all := []string{"read: ", "control: ", "prune: ", "compose: "}
	with := func(s string) []string {
		var out []string
		for _, p := range all {
			out = append(out, p+s)
		}
		return out
	}
	noCall := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		t.Fatalf("ran %s %q", name, args)
		return nil, nil
	}}
	if got := pluginDockerLines(noCall, dockerAccess{available: true, method: "socket"}, ""); !slices.Equal(got, with("available")) {
		t.Fatalf("socket: %q", got)
	}
	if got := pluginDockerLines(noCall, dockerAccess{}, ""); !slices.Equal(got, with("Docker is not available")) {
		t.Fatalf("no docker: %q", got)
	}

	var probed [][]string
	refuse := func(user string, allow func([]string) bool) fakeExec {
		probed = nil
		pre := []string{"-n", "-l"}
		if user != "" {
			pre = append(pre, "-U", user)
		}
		return fakeExec{fn: func(name string, args ...string) ([]byte, error) {
			if name == "sudo" && slices.Equal(args, pre) {
				return nil, errors.New("exit status 1")
			}
			if name != "sudo" || len(args) <= len(pre) || !slices.Equal(args[:len(pre)], pre) || args[len(pre)] != "docker" {
				t.Fatalf("not a sudo %q probe: %s %q", pre, name, args)
			}
			probed = append(probed, args[len(pre):])
			if allow(args[len(pre):]) {
				return []byte("/usr/bin/docker\n"), nil
			}
			return nil, errors.New("exit status 1")
		}}
	}
	sudo := dockerAccess{available: true, method: "sudo", sudo: true}
	got := pluginDockerLines(refuse("", func([]string) bool { return false }), sudo, "")
	want := []string{
		"read: needs a sudoers rule for docker ps, inspect, system df",
		"control: needs a sudoers rule for docker inspect, start, stop, restart, pause, unpause, kill",
		"prune: needs a sudoers rule for docker image prune, builder prune",
		"compose: needs a sudoers rule for docker ps, inspect, compose",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	id := strings.Repeat("0", 64)
	for _, argv := range [][]string{
		{"docker", "inspect", "--type", "container", "--format", dockerDetailFormat, id},
		{"docker", "system", "df", "--format", "json"},
		{"docker", "restart", "-t", "10", "--", id},
		{"docker", "kill", "-s", "KILL", "--", id},
		{"docker", "image", "prune", "-a", "-f", "--filter", "until=24h"},
		{"docker", "builder", "prune", "-f"},
		{"docker", "inspect", "--type", "container", "--format", dockerResolveFormat, "--", "x"},
		{"docker", "compose", "-p", "x", "--project-directory", "/srv/x", "-f", "/srv/x/compose.yaml", "up", "-d", "--no-build"},
		{"docker", "compose", "version"},
	} {
		if !slices.ContainsFunc(probed, func(p []string) bool { return slices.Equal(p, argv) }) {
			t.Errorf("never probed %q", argv)
		}
	}

	got = pluginDockerLines(refuse("trinetra", func(a []string) bool { return a[1] != "compose" && a[1] != "kill" && a[1] != "system" }), sudo, "trinetra")
	want = []string{"read: needs a sudoers rule for docker system df", "control: needs a sudoers rule for docker kill", "prune: available", "compose: needs a sudoers rule for docker compose"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}

	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", PluginDocker: want, ComposePlugin: "not installed"})
	for _, l := range []string{"plugin docker control: needs a sudoers rule for docker kill\n", "plugin docker prune: available\n", "docker compose plugin: not installed\n"} {
		if !strings.Contains(buf.String(), l) {
			t.Fatalf("missing %q in\n%s", l, buf.String())
		}
	}
}

func TestDoctorComposePluginLine(t *testing.T) {
	answer := func(out string, err error) fakeExec {
		return fakeExec{fn: func(name string, args ...string) ([]byte, error) {
			if !slices.Equal(args[len(args)-2:], []string{"compose", "version"}) {
				t.Fatalf("ran %s %q", name, args)
			}
			return []byte(out), err
		}}
	}
	sock := dockerAccess{available: true, method: "socket"}
	if got := composePluginLine(answer("Docker Compose version v2.29.1\n", nil), sock, ""); got != "available" {
		t.Fatal(got)
	}
	if got := composePluginLine(answer("docker: 'compose' is not a docker command.\n", errors.New("exit status 1")), sock, ""); got != "not installed" {
		t.Fatal(got)
	}
	if got := composePluginLine(answer("", nil), dockerAccess{}, ""); got != "Docker is not available" {
		t.Fatal(got)
	}
	sudo := dockerAccess{available: true, method: "sudo", sudo: true}
	if got := composePluginLine(answer("", errors.New("exit status 1")), sudo, ""); !strings.Contains(got, "sudoers rule does not allow docker compose") {
		t.Fatal(got)
	}
	var ran [][]string
	rec := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		ran = append(ran, append([]string{name}, args...))
		return []byte("Docker Compose version v2\n"), nil
	}}
	if got := composePluginLine(rec, sock, "trinetra"); got != "available" ||
		!slices.Equal(ran[len(ran)-1], []string{"sudo", "-n", "-u", "trinetra", "docker", "compose", "version"}) {
		t.Fatalf("%q %q", got, ran)
	}
}

func TestDoctorUnisolatedLine(t *testing.T) {
	sudo := dockerAccess{available: true, method: "sudo", sudo: true}
	sock := dockerAccess{available: true, method: "group"}
	on := []plugin.Installed{{ID: "a", State: plugin.StateEnabled}}
	off := []plugin.Installed{{ID: "a", State: plugin.StateInstalled}}
	const base = "WARNING plugins run unisolated as the daemon's user and are not a security boundary: they can use what that user can reach, such as the control token, the state directory and plugin grants"
	for name, c := range map[string]struct {
		state    unisolatedState
		recs     []plugin.Installed
		da       dockerAccess
		nnp      bool
		contains []string
	}{
		"sudo":            {unisolatedYes, on, sudo, true, []string{base, ", and Docker through sudo, which gives them root", "no_new_privs and the non-dumpable daemon only block sudo and ptrace"}},
		"socket":          {unisolatedYes, on, sock, true, []string{base, ", and Docker through its socket, which gives them root"}},
		"no docker":       {unisolatedYes, on, dockerAccess{}, true, []string{base}},
		"no nnp":          {unisolatedYes, on, sudo, false, []string{"nothing blocks sudo or ptrace on this platform"}},
		"isolated":        {unisolatedNo, on, sudo, true, nil},
		"nothing enabled": {unisolatedYes, off, sudo, true, nil},
		"unknown":         {unisolatedUnknown, on, sudo, true, []string{"unknown: plugins.allow_unisolated is set"}},
	} {
		got := unisolatedLine(c.state, c.recs, c.da, c.nnp)
		if len(c.contains) == 0 && got != "" {
			t.Errorf("%s: %q", name, got)
		}
		for _, w := range c.contains {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", name, got, w)
			}
		}
		if name == "no docker" && strings.Contains(got, "Docker") {
			t.Errorf("%s: %q", name, got)
		}
	}
	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", PluginUnisolated: "x", PluginDocker: []string{"read: available"}})
	if !strings.Contains(buf.String(), "plugin unisolated: x\nplugin docker read: available\n") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorUnisolatedState(t *testing.T) {
	none := string(pluginrt.TierNone)
	for name, c := range map[string]struct {
		allow    bool
		who      daemonIdentity
		inDaemon bool
		iso      string
		want     unisolatedState
	}{
		"not allowed":       {false, daemonIdentity{known: true}, false, none, unisolatedNo},
		"root daemon":       {true, daemonIdentity{known: true, root: true}, false, none, unisolatedNo},
		"daemon says none":  {true, daemonIdentity{known: true}, true, none, unisolatedYes},
		"daemon isolates":   {true, daemonIdentity{known: true}, true, string(pluginrt.TierNSUser), unisolatedNo},
		"same user probe":   {true, daemonIdentity{known: true}, false, none, unisolatedYes},
		"root doctor, down": {true, daemonIdentity{known: true, name: "trinetra"}, false, none, unisolatedUnknown},
		"unknown user":      {true, daemonIdentity{}, false, none, unisolatedUnknown},
	} {
		if got := unisolatedStateOf(c.allow, c.who, c.inDaemon, c.iso); got != c.want {
			t.Errorf("%s: %v want %v", name, got, c.want)
		}
	}
}

func TestSudoListNopasswd(t *testing.T) {
	list := `Matching Defaults entries for trinetra on host:
    env_reset, secure_path=/usr/sbin\:/usr/bin

User trinetra may run the following commands on host:
    (root) NOPASSWD: /usr/bin/docker ps *, /usr/bin/docker inspect *
    (root) /usr/bin/docker kill *, NOPASSWD: /usr/bin/docker start *
    (root) PASSWD: /usr/bin/docker stop *
`
	e := parseSudoList(list)
	for _, c := range []struct {
		argv            []string
		matched, nopass bool
	}{
		{[]string{"docker", "ps", "-a"}, true, true},
		{[]string{"docker", "inspect", "--type", "container", "--format", "{{.Id}}\t{{.Name}}", "--", "x"}, true, true},
		{[]string{"docker", "kill", "-s", "KILL", "--", "x"}, true, false},
		{[]string{"docker", "start", "--", "x"}, true, true},
		{[]string{"docker", "stop", "-t", "10", "--", "x"}, true, false},
		{[]string{"docker", "restart", "-t", "10", "--", "x"}, false, false},
	} {
		m, n := sudoNopass(e, c.argv)
		if m != c.matched || n != c.nopass {
			t.Errorf("%q: matched=%v nopass=%v", c.argv, m, n)
		}
	}
	all := parseSudoList("User u may run the following commands on h:\n    (ALL : ALL) NOPASSWD: ALL\n")
	if m, n := sudoNopass(all, []string{"docker", "ps"}); !m || !n {
		t.Fatal("ALL")
	}
	bare := parseSudoList("User u may run the following commands on h:\n    (root) /usr/bin/docker\n")
	if m, n := sudoNopass(bare, []string{"docker", "ps"}); !m || n {
		t.Fatal("bare path allows any args, with a password")
	}

	sudo := dockerAccess{available: true, method: "sudo", sudo: true}
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if slices.Equal(args, []string{"-n", "-l", "-U", "trinetra"}) {
			return []byte(list), nil
		}
		return []byte("/usr/bin/docker\n"), nil
	}}
	got := pluginDockerLines(x, sudo, "trinetra")
	if got[1] != "control: needs a NOPASSWD rule for docker stop, kill" {
		t.Fatalf("%q", got)
	}
}

func TestDockerSocketPath(t *testing.T) {
	for host, want := range map[string]string{
		"":                                  "/var/run/docker.sock",
		"unix:///srv/docker.sock":           "/srv/docker.sock",
		"unix:///run/user/1000/docker.sock": "",
		"tcp://127.0.0.1:2375":              "",
		"ssh://box":                         "",
		"unix://relative":                   "",
	} {
		got, ok := dockerSocketPath(host)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", host, got, ok)
		}
	}
}

func TestDoctorAsRootProbesTheDaemonUser(t *testing.T) {
	prevEuid, prevIn := doctorEuid, doctorInDaemon
	doctorEuid = func() int { return 0 }
	doctorInDaemon = func() bool { return false }
	t.Cleanup(func() { doctorEuid, doctorInDaemon = prevEuid, prevIn })
	show := "LoadState=loaded\nUser=trinetra\nEnvironment=FOO=1 DOCKER_HOST=unix:///srv/docker.sock\n"
	var ran [][]string
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		ran = append(ran, append([]string{name}, args...))
		switch {
		case name == "systemctl":
			return []byte(show), nil
		case name == "sudo" && len(args) > 5 && slices.Equal(args[:3], []string{"-n", "-l", "-U"}) && args[3] == "trinetra" && args[5] == "ps":
			return []byte("/usr/bin/docker\n"), nil
		}
		return nil, errors.New("exit status 1")
	}}
	who := doctorDaemonUser(x)
	if who != (daemonIdentity{known: true, name: "trinetra", dockerHost: "unix:///srv/docker.sock"}) {
		t.Fatalf("daemon user %+v", who)
	}
	da := probeDockerAs(x, who)
	if !da.available || !da.sudo || da.method != "sudo" {
		t.Fatalf("%+v", da)
	}
	if !slices.ContainsFunc(ran, func(a []string) bool {
		return slices.Equal(a, []string{"sudo", "-n", "-u", "trinetra", "test", "-w", "/srv/docker.sock"})
	}) {
		t.Fatalf("socket access not probed as the daemon user: %q", ran)
	}
	for _, a := range ran {
		if a[0] == "docker" || (a[0] == "sudo" && slices.Contains(a, "docker") && !slices.Contains(a, "-l")) {
			t.Fatalf("ran docker: %q", a)
		}
	}

	rep := buildDoctorReport(x, fakeFS{}, config.Default(), nil)
	if rep.DockerAccess != "available=true method=sudo (as trinetra)" || !strings.Contains(rep.PluginControl[0], "daemon does not run as root") {
		t.Fatalf("%q %q", rep.DockerAccess, rep.PluginControl)
	}
	if !slices.Contains(rep.PluginDocker, "control: needs a sudoers rule for docker inspect, start, stop, restart, pause, unpause, kill") {
		t.Fatalf("%q", rep.PluginDocker)
	}
	if da := probeDockerAs(x, daemonIdentity{known: true, name: "trinetra", dockerHost: "tcp://h:2375"}); da.method != "unknown" || da.available {
		t.Fatalf("tcp: %+v", da)
	}

	for out, want := range map[string]daemonIdentity{
		"LoadState=loaded\nUser=\n":     {known: true, root: true},
		"LoadState=loaded\nUser=root\n": {known: true, root: true},
		"LoadState=loaded\nUser=0\n":    {known: true, root: true},
		"LoadState=not-found\nUser=\n":  {},
		"LoadState=loaded\nUser=-bad\n": {},
	} {
		got := doctorDaemonUser(fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(out), nil }})
		if got != want {
			t.Errorf("%q: %+v want %+v", out, got, want)
		}
	}
	if got := doctorDaemonUser(fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errors.New("no systemd") }}); got != (daemonIdentity{}) {
		t.Fatalf("no systemctl: %+v", got)
	}
	unknown := fakeExec{fn: func(name string, args ...string) ([]byte, error) { return nil, errors.New("no systemd") }}
	rep = buildDoctorReport(unknown, fakeFS{}, config.Default(), nil)
	if !strings.Contains(rep.PluginControl[0], "daemon user unknown") || !strings.Contains(rep.DockerAccess, "the daemon's user is unknown") {
		t.Fatalf("%q %q", rep.PluginControl, rep.DockerAccess)
	}

	doctorEuid = func() int { return 1000 }
	if got := doctorDaemonUser(x); got != (daemonIdentity{known: true}) {
		t.Fatalf("not root: %+v", got)
	}
}

func TestDoctorPrefersTheRunningDaemonsReport(t *testing.T) {
	prev := doctorDaemonReportFn
	t.Cleanup(func() { doctorDaemonReportFn = prev })
	doctorDaemonReportFn = func() (core.DoctorReport, bool) {
		return core.DoctorReport{DockerAccess: "available=true method=sudo", StoreStats: "from the daemon"}, true
	}
	var out bytes.Buffer
	stdout = &out
	if code := Main([]string{"doctor"}); code != 0 {
		t.Fatalf("doctor exit=%d", code)
	}
	if !strings.Contains(out.String(), "time-series: from the daemon\n") {
		t.Fatalf("%s", out.String())
	}
}

func TestDoctorOwnContainerLine(t *testing.T) {
	id := "444f2254d870b008082f7eae74f7b5b779c4f9ff9aea5b8e4e1d5207144c53d9"
	cases := []struct {
		own        pluginhost.Own
		reason     string
		line, note string
	}{
		{pluginhost.Own{ContainerID: id}, "Trinetra runs in container " + id, "444f2254d870", ""},
		{pluginhost.Own{}, "Trinetra is not in a container", "not in a container", ""},
		{pluginhost.Own{Unknown: true}, "Trinetra runs in a container it cannot identify; container control is off",
			"in a container it cannot identify: container control is off", ""},
		{pluginhost.Own{Unknown: true}, "could not tell whether Trinetra runs in a container; container control is off: open /proc/self/mountinfo: no such file",
			"could not tell whether it runs in a container: container control is off", "could not tell whether Trinetra runs in a container; container control is off: open /proc/self/mountinfo: no such file"},
	}
	for _, c := range cases {
		line, note := ownContainerLine(c.own, c.reason)
		if line != c.line || note != c.note {
			t.Errorf("%+v %q: got %q / %q, want %q / %q", c.own, c.reason, line, note, c.line, c.note)
		}
	}

	dir := filepath.Join("testdata", "own", "cgroup-mismatch")
	own, reason := detectOwn(ownFixture{dir}, func(p string) bool { return p == "/.dockerenv" })
	line, note := ownContainerLine(own, reason)
	if line != "in a container it cannot identify: container control is off" ||
		!strings.Contains(note, "most likely it shares the network of container 52f590e3c468") || !strings.Contains(note, "host's cgroup namespace") {
		t.Fatalf("netpeer with the host's cgroup namespace: %q / %q", line, note)
	}

	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", OwnContainer: line, OwnContainerNote: note})
	if !strings.Contains(buf.String(), "Trinetra's own container: "+line+"\n  "+note+"\n") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorAuditLogLine(t *testing.T) {
	dir := t.TempDir()
	if got := auditLogLine(dir); got != "0 B, 0 rotated files" {
		t.Fatal(got)
	}
	p := filepath.Join(dir, plugin.AuditFileName)
	if err := os.WriteFile(p, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".1", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := auditLogLine(dir); got != "2.0 KiB, 1 rotated file" {
		t.Fatal(got)
	}
	if err := os.WriteFile(p+".2", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := auditLogLine(dir); got != "3.0 MiB, 2 rotated files" {
		t.Fatal(got)
	}
	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", PluginAuditLog: "3.0 MiB, 2 rotated files"})
	if !strings.Contains(buf.String(), "plugin audit log: 3.0 MiB, 2 rotated files\n") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorErrorsLine(t *testing.T) {
	now := time.Now()
	dir := filepath.Join(t.TempDir(), "errors")
	line, notes := doctorErrors(dir, now)
	if line != "0 in the last 24 h, 0 crash reports" {
		t.Fatalf("missing dir: %q", line)
	}
	if want := []string{"journal: " + dir + " does not exist; the daemon creates it at start: sudo systemctl restart trinetra"}; !slices.Equal(notes, want) {
		t.Fatalf("notes %q", notes)
	}

	writeJournal(t, dir,
		journalRec("aaaaaaaaaaaa", "old", now.Add(-25*time.Hour), 7),
		journalRec("aaaaaaaaaaaa", "a", now.Add(-2*time.Hour), 2),
		journalRec("bbbbbbbbbbbb", "b", now.Add(-time.Minute), 1),
	)
	line, notes = doctorErrors(dir, now)
	if line != "3 in the last 24 h, 0 crash reports" {
		t.Fatalf("%q", line)
	}
	fi, _ := os.Stat(filepath.Join(dir, errlog.FileName))
	if want := []string{"journal: " + dir + ", " + binarySize(fi.Size()) + " in 1 file"}; !slices.Equal(notes, want) {
		t.Fatalf("notes %q", notes)
	}

	for i, ts := range []string{"2026-12-11T09:00:00.5Z", "2026-12-11T10:00:00.25Z"} {
		if _, err := errlog.WriteCrash(dir, errlog.CrashReport{Time: ts, Process: "trinetra", Source: "panic"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		if line, _ = doctorErrors(dir, now); i == 0 && line != "3 in the last 24 h, 1 crash report (latest 2026-12-11T09:00:00Z)" {
			t.Fatalf("%q", line)
		}
	}
	if line, _ = doctorErrors(dir, now); line != "3 in the last 24 h, 2 crash reports (latest 2026-12-11T10:00:00Z)" {
		t.Fatalf("%q", line)
	}

	var buf bytes.Buffer
	renderDoctorReport(&buf, core.DoctorReport{StoreStats: "unavailable", Errors: line, ErrorsNotes: []string{"journal: x"}})
	if !strings.Contains(buf.String(), "errors: 3 in the last 24 h, 2 crash reports (latest 2026-12-11T10:00:00Z)\n  journal: x\ntime-series: unavailable\n") {
		t.Fatalf("%s", buf.String())
	}
}

func TestDoctorErrorsHints(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	dir := filepath.Join(root, "errors")
	writeJournal(t, dir, journalRec("aaaaaaaaaaaa", "a", now, 1))
	if err := os.WriteFile(filepath.Join(dir, errlog.FileName+".1"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, errlog.FileName+".1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, notes := doctorErrors(dir, now)
	want := []string{
		"journal: " + dir + ", ",
		dir + " has mode 0755, want 0700; fix: sudo chmod 700 " + dir,
		"1 file under " + dir + " is not mode 0600; fix: sudo find " + dir + " -type f -exec chmod 600 {} +",
	}
	if len(notes) != 3 || !strings.HasPrefix(notes[0], want[0]) || !strings.HasSuffix(notes[0], " in 2 files") || notes[1] != want[1] || notes[2] != want[2] {
		t.Fatalf("notes %q", notes)
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := strings.TrimPrefix(notes[2], "1 file under "+dir+" is not mode 0600; fix: sudo ")
	args := strings.Fields(cmd)
	if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("chmod", "700", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, notes = doctorErrors(dir, now); len(notes) != 1 {
		t.Fatalf("hints did not fix it: %q", notes)
	}

	notDir := filepath.Join(root, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	line, notes := doctorErrors(notDir, now)
	if line != "unreadable: "+notDir+" is not a directory" ||
		!slices.Equal(notes, []string{"fix: sudo mv " + notDir + " " + notDir + ".old, then sudo systemctl restart trinetra"}) {
		t.Fatalf("%q %q", line, notes)
	}

	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	line, notes = doctorErrors(link, now)
	if line != "0 in the last 24 h, 0 crash reports" ||
		!slices.Equal(notes, []string{"journal: " + link + ", 0 B in 0 files", link + " is a symlink, so crash reports cannot be written; fix: sudo mv " + link + " " + link + ".old, then sudo systemctl restart trinetra"}) {
		t.Fatalf("%q %q", line, notes)
	}

	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		line, notes = doctorErrors(dir, now)
		if !strings.HasPrefix(line, "unreadable: ") || !strings.Contains(line, "permission denied") ||
			!slices.Equal(notes, []string{"fix: run doctor as root: sudo trinetra doctor"}) {
			t.Fatalf("mode 0 dir: %q %q", line, notes)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, errlog.FileName), 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, errlog.FileName+".1")); err != nil {
			t.Fatal(err)
		}
		line, notes = doctorErrors(dir, now)
		if !strings.HasPrefix(line, "unreadable: ") || !slices.Contains(notes, "fix: run doctor as root: sudo trinetra doctor") {
			t.Fatalf("%q %q", line, notes)
		}
	}
}

func TestDoctorLineOrder(t *testing.T) {
	rep := core.DoctorReport{
		DockerAccess:      "available=true method=socket",
		SmartctlAvailable: true,
		ZpoolAvailable:    true,
		ZFSCollect:        "auto",
		ThermalZones:      2,
		TargetsDiscovered: 5,
		ContainerStatsOn:  true,
		ServicesOn:        true,
		SmartAttrsOn:      true,
		Isolation:         "namespace",
		IsolationNotes:    []string{"n1"},
		PluginPing:        "datagram",
		PluginLogRoots:    "/var/log",
		PluginControl:     []string{"read"},
		OwnContainer:      "not in a container",
		PluginUnisolated:  "off",
		PluginDocker:      []string{"read: ok"},
		ComposePlugin:     "installed",
		PluginAuditLog:    "0 B, 0 rotated files",
		Errors:            "3 in the last 24 h, 0 crash reports",
		ErrorsNotes:       []string{"journal: /var/lib/trinetra/errors, 1.0 KiB in 1 file"},
		StoreStats:        "3 series, 1.2 MB on disk (raw+1m)",
		StoreWarning:      "w",
	}
	var buf bytes.Buffer
	renderDoctorReport(&buf, rep)
	want := "docker: available=true method=socket\n" +
		"smartctl: ok\n" +
		"zpool: ok (collect.zfs=auto)\n" +
		"thermal zones: 2\n" +
		"targets discovered: 5\n" +
		"collectors: container_stats=on net_throughput=off services=on processes=off smart_attrs=on\n" +
		"plugin isolation: namespace\n" +
		"  n1\n" +
		"plugin ping: datagram\n" +
		"plugin log roots: /var/log\n" +
		"plugin control: read\n" +
		"Trinetra's own container: not in a container\n" +
		"plugin unisolated: off\n" +
		"plugin docker read: ok\n" +
		"docker compose plugin: installed\n" +
		"plugin audit log: 0 B, 0 rotated files\n" +
		"errors: 3 in the last 24 h, 0 crash reports\n" +
		"  journal: /var/lib/trinetra/errors, 1.0 KiB in 1 file\n" +
		"time-series: 3 series, 1.2 MB on disk (raw+1m)\n" +
		"WARNING: w\n"
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

func TestBuildDoctorReportReadsJournal(t *testing.T) {
	prev := stateDir
	stateDir = t.TempDir()
	t.Cleanup(func() { stateDir = prev })
	writeJournal(t, errlog.Dir(stateDir), journalRec("aaaaaaaaaaaa", "a", time.Now(), 4))
	rep := buildDoctorReport(fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errNotExist }}, fakeFS{}, config.Default(), nil)
	if rep.Errors != "4 in the last 24 h, 0 crash reports" || len(rep.ErrorsNotes) != 1 {
		t.Fatalf("%q %q", rep.Errors, rep.ErrorsNotes)
	}
}
