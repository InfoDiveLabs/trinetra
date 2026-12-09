package trinetra

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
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
	if len(lines) != 8 {
		t.Fatalf("doctor printed %d lines, want 8; got:\n%s", len(lines), got)
	}
	wantPrefixes := []string{
		"docker: available=",
		"smartctl: ",
		"zpool: ",
		"thermal zones: ",
		"targets discovered: ",
		"collectors: container_stats=",
		"plugin control: ",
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
	got := pluginControlLines(c, nil, true)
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
	}, false)
	want = []string{
		"unverified plugins up to medium; pushed control accepted; deny list: db, web-*; daemon does not run as root",
		"wide holds docker.control (high), above the unverified cap (medium)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}
