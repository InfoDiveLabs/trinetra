package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type probeRig struct {
	h      *Host
	reg    *Registrar
	inv    *fakeInv
	mu     sync.Mutex
	now    time.Time
	runs   int
	argv   [][]string
	out    []byte
	exit   int
	runErr error
	gate   chan struct{}
	enter  chan struct{}
	reads  []int
	insts  []string
}

const testProbePerm = manifest.PermHostInfo

func newProbeRig(t *testing.T, rows ...Probe) *probeRig {
	t.Helper()
	r := &probeRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: time.Unix(1_800_000_000, 0), out: []byte("ok\n")}
	oldT, oldP, oldR := probeTable, protocol.ProbePerm, probeIsRoot
	t.Cleanup(func() { probeTable, protocol.ProbePerm, probeIsRoot = oldT, oldP, oldR })
	probeTable = rows
	protocol.ProbePerm = map[string]manifest.Permission{}
	for _, row := range rows {
		protocol.ProbePerm[row.Name] = testProbePerm
	}
	probeIsRoot = func() bool { return true }
	r.h = NewHost(HostDeps{
		Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg,
		Now: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		ProbeRun: func(ctx context.Context, argv []string, max int) ([]byte, int, error) {
			r.mu.Lock()
			r.runs++
			r.argv = append(r.argv, argv)
			out, exit, err, gate, enter := r.out, r.exit, r.runErr, r.gate, r.enter
			r.mu.Unlock()
			if enter != nil {
				enter <- struct{}{}
			}
			if gate != nil {
				<-gate
			}
			return out, exit, err
		},
		ProbeRead: func(ctx context.Context, path string, max int) ([]byte, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.runs++
			r.reads = append(r.reads, max)
			return r.out, r.runErr
		},
	})
	return r
}

func (r *probeRig) enable(t *testing.T, id string, perms ...manifest.Permission) {
	t.Helper()
	p := enabledPlugin(id, perms...)
	p.Manifest.HostAPI = "^1.3"
	r.inv.add(p)
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func (r *probeRig) count() int { r.mu.Lock(); defer r.mu.Unlock(); return r.runs }

func row(name string) Probe {
	return Probe{Name: name, Argv: []string{"uptime"}, Timeout: 2 * time.Second}
}

func TestProbeNeedsItsPermission(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", manifest.PermMetricsRead)
	_, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "probe host.uptime needs "+string(testProbePerm)) {
		t.Fatalf("got %v", err)
	}
	if r.count() != 0 {
		t.Fatal("ran")
	}
}

func TestUnknownProbe(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	_, err := r.h.Probe("p", protocol.ProbeRequest{Name: "nope"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), `unknown probe "nope"`) {
		t.Fatalf("got %v", err)
	}
}

func TestProbeReturnsOutputAndExit(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.out, r.exit = []byte("bad\n"), 3
	got, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"})
	if err != nil || got.ExitCode != 3 || string(got.Output) != "bad\n" || got.Truncated || got.At != r.now.Unix() {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestProbeOutputCap(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.out = bytes.Repeat([]byte("x"), 100<<10)
	got, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"})
	if err != nil || len(got.Output) != protocol.DefaultProbeOutput || !got.Truncated {
		t.Fatalf("got %d %v %v", len(got.Output), got.Truncated, err)
	}
}

func TestProbeCache(t *testing.T) {
	rw := row("host.uptime")
	rw.Cache = 10 * time.Second
	r := newProbeRig(t, rw)
	r.enable(t, "a", testProbePerm)
	r.enable(t, "b", testProbePerm)
	for _, id := range []string{"a", "a", "b"} {
		if _, err := r.h.Probe(id, protocol.ProbeRequest{Name: "host.uptime"}); err != nil {
			t.Fatal(err)
		}
	}
	if r.count() != 1 {
		t.Fatalf("runs %d", r.count())
	}
	r.mu.Lock()
	r.now = r.now.Add(11 * time.Second)
	r.mu.Unlock()
	if _, err := r.h.Probe("a", protocol.ProbeRequest{Name: "host.uptime"}); err != nil || r.count() != 2 {
		t.Fatalf("runs %d %v", r.count(), err)
	}
}

func TestProbeInstanceMustBeListed(t *testing.T) {
	plain := row("host.plain")
	inst := row("host.inst")
	inst.Cache = 5 * time.Second
	inst.Instances = func(HostDeps) []string { return []string{"web", "db"} }
	r := newProbeRig(t, plain, inst)
	r.enable(t, "p", testProbePerm)
	for _, c := range []protocol.ProbeRequest{
		{Name: "host.inst", Instance: "other"}, {Name: "host.inst", Instance: "--flag"},
		{Name: "host.inst", Instance: "-v"}, {Name: "host.plain", Instance: "web"},
	} {
		if _, err := r.h.Probe("p", c); err == nil {
			t.Fatalf("%+v accepted", c)
		}
	}
	if r.count() != 0 {
		t.Fatal("ran")
	}
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "web"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"uptime", "--", "web"}
	if got := r.argv[0]; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("argv %v", got)
	}
}

func TestProbeNotAvailable(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.runErr = fs.ErrNotExist
	_, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"})
	if !errors.Is(err, protocol.ErrNotAvailable) || !strings.Contains(err.Error(), "uptime is not available on this host") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeNeedsRoot(t *testing.T) {
	rw := row("host.uptime")
	rw.Root = true
	r := newProbeRig(t, rw)
	r.enable(t, "p", testProbePerm)
	probeIsRoot = func() bool { return false }
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, protocol.ErrNeedsRoot) || r.count() != 0 {
		t.Fatalf("got %v", err)
	}
}

func TestProbeRateAndInflight(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	for i := 0; i < protocol.ProbeCallsPerMinute; i++ {
		if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("got %v", err)
	}
	r.mu.Lock()
	r.now = r.now.Add(2 * time.Minute)
	r.gate, r.enter = make(chan struct{}), make(chan struct{}, 4)
	r.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxProbeInflight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"}) }()
		<-r.enter
	}
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	close(r.gate)
	wg.Wait()
}

func TestProbeFileRow(t *testing.T) {
	r := newProbeRig(t, Probe{Name: "host.meminfo", File: "/proc/meminfo", Timeout: time.Second, MaxOut: 1000})
	r.enable(t, "p", testProbePerm)
	got, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.meminfo"})
	if err != nil || string(got.Output) != "ok\n" || len(r.reads) != 1 || r.reads[0] != 1001 {
		t.Fatalf("got %+v %v %v", got, err, r.reads)
	}
}

func TestProbeDockerRow(t *testing.T) {
	r := newProbeRig(t, Probe{Name: "docker.disk", Argv: []string{"system", "df"}, Docker: true, Timeout: time.Second})
	r.h.d.DockerPrefix = func() []string { return []string{"sudo", "-n", "docker"} }
	r.enable(t, "p", testProbePerm)
	r.exit = 1
	got, err := r.h.Probe("p", protocol.ProbeRequest{Name: "docker.disk"})
	if err != nil || got.ExitCode != 1 || strings.Join(r.argv[0], " ") != "sudo -n docker system df" {
		t.Fatalf("got %+v %v %v", got, err, r.argv)
	}
	r.h.d.DockerPrefix = func() []string { return nil }
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "docker.disk"}); !errors.Is(err, protocol.ErrNotAvailable) {
		t.Fatalf("got %v", err)
	}
}

func TestProbeAdmitsBeforeInstances(t *testing.T) {
	calls := 0
	rw := row("host.inst")
	rw.Cache = 5 * time.Second
	rw.Instances = func(HostDeps) []string { calls++; return []string{"a"} }
	r := newProbeRig(t, rw)
	r.enable(t, "p", testProbePerm)
	for i := 0; i < protocol.ProbeCallsPerMinute+10; i++ {
		r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "a"})
	}
	if calls != protocol.ProbeCallsPerMinute {
		t.Fatalf("Instances called %d times", calls)
	}
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "zz"}); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("got %v", err)
	}
}

func TestProbeInstanceRefusalSentinel(t *testing.T) {
	rw := row("host.inst")
	rw.Cache = 5 * time.Second
	rw.Instances = func(HostDeps) []string { return []string{"a"} }
	r := newProbeRig(t, rw)
	r.enable(t, "p", testProbePerm)
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "b"}); !errors.Is(err, ErrProbeInstance) {
		t.Fatalf("got %v", err)
	}
}

func TestProbeBadNameNotEchoed(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	_, err := r.h.Probe("p", protocol.ProbeRequest{Name: "evil\x1b[31m" + strings.Repeat("A", 500)})
	if !errors.Is(err, protocol.ErrPermissionDenied) || strings.Contains(err.Error(), "evil") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeCacheEvictsAndForgetClears(t *testing.T) {
	rw := row("host.inst")
	rw.Cache = 5 * time.Second
	rw.Instances = func(HostDeps) []string { return []string{"a", "b"} }
	r := newProbeRig(t, rw)
	r.enable(t, "p", testProbePerm)
	r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "a"})
	r.mu.Lock()
	r.now = r.now.Add(6 * time.Second)
	r.mu.Unlock()
	r.h.Probe("p", protocol.ProbeRequest{Name: "host.inst", Instance: "b"})
	if n := len(r.h.probes.cache); n != 1 {
		t.Fatalf("cache holds %d", n)
	}
	r.h.Forget("p")
	if len(r.h.probes.lim.calls["p"]) != 0 {
		t.Fatal("calls kept")
	}
}

func TestCheckProbeRow(t *testing.T) {
	ok := []Probe{
		{Name: "host.a", Argv: []string{"uptime"}, Timeout: time.Second},
		{Name: "host.b", File: "/proc/meminfo", Timeout: time.Second},
		{Name: "docker.a", Argv: []string{"system", "df"}, Docker: true, Timeout: time.Second},
		{Name: "docker.b", Argv: []string{"network", "ls", "-q"}, Docker: true, Timeout: time.Second},
	}
	for _, p := range ok {
		if err := checkProbeRow(p); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
	inst := func(HostDeps) []string { return nil }
	bad := []Probe{
		{Name: "host.a", File: "proc/meminfo"},
		{Name: "host.a", File: "/proc/../etc/shadow"},
		{Name: "host.a", File: "/proc//meminfo"},
		{Name: "host.a", File: "/home/x/y"},
		{Name: "host.a", File: "/proc/meminfo", Instances: inst},
		{Name: "host.a", File: "/proc/meminfo", Docker: true},
		{Name: "host.a", File: "/proc/meminfo", Argv: []string{"ls"}},
		{Name: "host.a", Argv: []string{"sh", "-c", "x"}},
		{Name: "host.a", Argv: []string{"env"}},
		{Name: "host.a", Argv: []string{"sudo", "ls"}},
		{Name: "host.a", Argv: []string{"xargs"}},
		{Name: "host.a", Argv: []string{"/bin/ls"}},
		{Name: "host.a", Argv: []string{"ls", "--"}},
		{Name: "docker.a", Argv: []string{"run", "x"}, Docker: true},
		{Name: "docker.a", Argv: []string{"exec", "x"}, Docker: true},
		{Name: "docker.a", Argv: []string{"system", "prune"}, Docker: true},
		{Name: "docker.a", Argv: []string{"stats"}, Docker: true},
		{Name: "docker.a", Argv: []string{"network", "rm"}, Docker: true},
		{Name: "docker.a", Argv: []string{"sh"}, Docker: true},
		{Name: "BAD", Argv: []string{"ls"}},
		{Name: "host.a", Argv: []string{"ls", "a b"}},
		{Name: "host.a", Argv: []string{"ls", "{{.Config.Env}}"}},
		{Name: "host.a", Argv: []string{"ls"}, Instances: inst, Cache: time.Second},
		{Name: "host.a", Argv: []string{"ls"}, MaxOut: protocol.MaxProbeOutput + 1},
		{Name: "host.a", Argv: []string{"ls"}, Timeout: 21 * time.Second},
		{Name: "host.a", Argv: []string{"ls"}, Timeout: time.Millisecond},
	}
	for _, p := range bad {
		if p.Timeout == 0 {
			p.Timeout = time.Second
		}
		if checkProbeRow(p) == nil {
			t.Errorf("accepted %+v", p)
		}
	}
}

func TestProbeTableShape(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range probeTable {
		if err := checkProbeRow(p); err != nil || seen[p.Name] {
			t.Errorf("%s: %v", p.Name, err)
		}
		seen[p.Name] = true
		perm, ok := protocol.ProbePerm[p.Name]
		if !ok || manifest.InfoOf(perm).Mode != manifest.ModeRead {
			t.Errorf("%s: permission %q missing or not read", p.Name, perm)
		}
	}
	for name := range protocol.ProbePerm {
		if !seen[name] {
			t.Errorf("ProbePerm names %s without a row", name)
		}
	}
}

var (
	probeFileRoots = []string{"/proc/", "/sys/", "/etc/", "/run/"}
	probeNoArgv0   = []string{"sh", "bash", "env", "sudo", "xargs"}
	probeDockerOK  = [][]string{{"ps"}, {"images"}, {"info"}, {"version"}, {"system", "df"}, {"stats", "--no-stream"},
		{"top"}, {"port"}, {"network", "ls"}, {"network", "inspect"}, {"volume", "ls"}, {"volume", "inspect"}}
)

func checkProbeRow(p Probe) error {
	if !probeNameRE.MatchString(p.Name) {
		return fmt.Errorf("name %q", p.Name)
	}
	if (len(p.Argv) == 0) == (p.File == "") {
		return errors.New("want exactly one of Argv and File")
	}
	if p.Timeout < time.Second || p.Timeout > 20*time.Second {
		return fmt.Errorf("timeout %v", p.Timeout)
	}
	if p.MaxOut > protocol.MaxProbeOutput {
		return fmt.Errorf("max out %d", p.MaxOut)
	}
	if p.Instances != nil && p.Cache < 5*time.Second {
		return errors.New("instances need cache >= 5s")
	}
	if p.File != "" {
		if p.Docker || p.Instances != nil {
			return errors.New("a File row takes no Docker or Instances")
		}
		if !filepath.IsAbs(p.File) || filepath.Clean(p.File) != p.File || !slices.ContainsFunc(probeFileRoots, func(r string) bool { return strings.HasPrefix(p.File, r) }) {
			return fmt.Errorf("file %q", p.File)
		}
		return nil
	}
	if slices.ContainsFunc(p.Argv, func(a string) bool { return strings.ContainsAny(a, "%{$` \t\n") }) {
		return fmt.Errorf("argv %q", p.Argv)
	}
	if strings.Contains(p.Argv[0], "/") || slices.Contains(probeNoArgv0, p.Argv[0]) || slices.Contains(p.Argv, "--") {
		return fmt.Errorf("argv %q", p.Argv)
	}
	if p.Docker && !slices.ContainsFunc(probeDockerOK, func(a []string) bool { return slices.Equal(p.Argv[:min(len(a), len(p.Argv))], a) }) {
		return fmt.Errorf("docker argv %q is not on the read-only list", p.Argv)
	}
	if p.Docker && slices.Equal(p.Argv[:min(2, len(p.Argv))], []string{"system", "df"}) && slices.ContainsFunc(p.Argv, func(a string) bool {
		return a == "-v" || a == "--verbose" || strings.HasPrefix(a, "-v=") || strings.HasPrefix(a, "--verbose=")
	}) {
		return fmt.Errorf("docker argv %q lists objects", p.Argv)
	}
	if p.Docker && isObjectListing(p.Argv) && jsonFormat(p.Argv) {
		return fmt.Errorf("docker argv %q prints per-object JSON", p.Argv)
	}
	return nil
}

func isObjectListing(argv []string) bool {
	return argv[0] == "ps" || len(argv) > 1 && (argv[0] == "container" && (argv[1] == "ls" || argv[1] == "list") || argv[0] == "volume" && argv[1] == "ls")
}

func jsonFormat(argv []string) bool {
	for i, a := range argv {
		if strings.HasPrefix(a, "--format=") && strings.Contains(a, "json") || a == "--format" && i+1 < len(argv) && strings.Contains(argv[i+1], "json") {
			return true
		}
	}
	return false
}

func realProbe(t *testing.T, name string) (Probe, manifest.Permission) {
	t.Helper()
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == name })
	perm, ok := protocol.ProbePerm[name]
	if i < 0 || !ok {
		t.Fatalf("no %s row", name)
	}
	return probeTable[i], perm
}

func TestDockerDfProbeRow(t *testing.T) {
	df, perm := realProbe(t, "docker.df")
	if perm != manifest.PermDockerRead || !df.Docker || df.Timeout != 20*time.Second || df.MaxOut != 1<<20 || df.Cache != 60*time.Second {
		t.Fatalf("%+v %s", df, perm)
	}
	r := newProbeRig(t, df)
	protocol.ProbePerm["docker.df"] = perm
	r.h.d.DockerPrefix = func() []string { return []string{"sudo", "-n", "docker"} }
	r.enable(t, "p", manifest.PermDockerRead)
	if _, err := r.h.Probe("p", protocol.ProbeRequest{Name: "docker.df"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.argv[0], " "); got != "sudo -n docker system df --format json" {
		t.Fatalf("argv %q", got)
	}
}

func TestProbeCacheIsCallerIndependent(t *testing.T) {
	df, perm := realProbe(t, "docker.df")
	r := newProbeRig(t, df)
	protocol.ProbePerm["docker.df"] = perm
	r.h.d.DockerPrefix = func() []string { return []string{"docker"} }
	r.out = []byte(`{"Images":[]}`)
	r.enable(t, "a", manifest.PermDockerRead)
	r.enable(t, "b", manifest.PermDockerRead)
	r.enable(t, "c", manifest.PermMetricsRead)
	a, err := r.h.Probe("a", protocol.ProbeRequest{Name: "docker.df"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.h.Probe("b", protocol.ProbeRequest{Name: "docker.df"})
	if err != nil || !bytes.Equal(a.Output, b.Output) || r.count() != 1 {
		t.Fatalf("%q %q %v runs %d", a.Output, b.Output, err, r.count())
	}
	if _, err := r.h.Probe("c", protocol.ProbeRequest{Name: "docker.df"}); !errors.Is(err, protocol.ErrPermissionDenied) || r.count() != 1 {
		t.Fatalf("c: %v runs %d", err, r.count())
	}
}

func TestNoProbeRowInspectsContainers(t *testing.T) {
	ok := Probe{Name: "docker.x", Docker: true, Timeout: time.Second}
	for _, argv := range [][]string{{"inspect", "web"}, {"inspect", "--type", "container"}, {"inspect"},
		{"container", "inspect", "web"}, {"image", "inspect", "nginx"}, {"ps", "--format", "json"}} {
		p := ok
		p.Argv = argv
		if checkProbeRow(p) == nil {
			t.Errorf("accepted %q", argv)
		}
	}
	for _, argv := range [][]string{{"network", "inspect", "bridge"}, {"volume", "inspect", "data"}} {
		p := ok
		p.Argv = argv
		if err := checkProbeRow(p); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, p := range probeTable {
		if p.Docker && len(p.Argv) > 0 && p.Argv[0] == "inspect" {
			t.Errorf("%s inspects containers", p.Name)
		}
	}
}

func TestDockerRowsEmitNoPerObjectDetail(t *testing.T) {
	ok := Probe{Name: "docker.x", Docker: true, Timeout: time.Second}
	for _, argv := range [][]string{
		{"system", "df", "-v"}, {"system", "df", "--verbose", "--format", "json"}, {"system", "df", "--format", "json", "-v"},
		{"system", "df", "-v=true", "--format", "json"}, {"system", "df", "--verbose=true"}, {"volume", "ls", "--format", "json"}, {"volume", "ls", "--format=json"},
		{"ps", "--format", "json"}, {"ps", "-a", "--format=json"}, {"container", "ls", "--format", "json"}, {"container", "list", "--format", "json"},
	} {
		p := ok
		p.Argv = argv
		if checkProbeRow(p) == nil {
			t.Errorf("accepted %q", argv)
		}
	}
	for _, argv := range [][]string{{"system", "df", "--format", "json"}, {"system", "df"}, {"ps", "-q"}} {
		p := ok
		p.Argv = argv
		if err := checkProbeRow(p); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

func TestDockerDfArgvIsTheProbeRow(t *testing.T) {
	got := DockerDfArgv()
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == "docker.df" })
	if i < 0 || !slices.Equal(got, probeTable[i].Argv) {
		t.Fatalf("%q", got)
	}
	got[0] = "changed"
	if probeTable[i].Argv[0] == "changed" {
		t.Fatal("returned the table's own slice")
	}
}
