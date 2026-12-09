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
		{Name: "host.a", Argv: []string{"uptime"}},
		{Name: "host.b", File: "/proc/meminfo"},
		{Name: "docker.a", Argv: []string{"system", "df"}, Docker: true},
		{Name: "docker.b", Argv: []string{"network", "ls", "-q"}, Docker: true},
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
	}
	for _, p := range bad {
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
		for _, a := range p.Argv {
			if strings.ContainsAny(a, "%{$` \t\n") {
				t.Errorf("%s: argv element %q", p.Name, a)
			}
		}
		if p.Timeout < time.Second || p.Timeout > 20*time.Second {
			t.Errorf("%s: timeout %v", p.Name, p.Timeout)
		}
		if p.MaxOut > protocol.MaxProbeOutput {
			t.Errorf("%s: max out", p.Name)
		}
		if p.Instances != nil && p.Cache < 5*time.Second {
			t.Errorf("%s: instances need cache >= 5s", p.Name)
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
	probeDockerOK  = [][]string{{"ps"}, {"inspect"}, {"images"}, {"info"}, {"version"}, {"system", "df"}, {"stats", "--no-stream"},
		{"top"}, {"port"}, {"network", "ls"}, {"network", "inspect"}, {"volume", "ls"}, {"volume", "inspect"}}
)

func checkProbeRow(p Probe) error {
	if !probeNameRE.MatchString(p.Name) {
		return fmt.Errorf("name %q", p.Name)
	}
	if (len(p.Argv) == 0) == (p.File == "") {
		return errors.New("want exactly one of Argv and File")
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
	if strings.Contains(p.Argv[0], "/") || slices.Contains(probeNoArgv0, p.Argv[0]) || slices.Contains(p.Argv, "--") {
		return fmt.Errorf("argv %q", p.Argv)
	}
	if p.Docker && !slices.ContainsFunc(probeDockerOK, func(a []string) bool { return slices.Equal(p.Argv[:min(len(a), len(p.Argv))], a) }) {
		return fmt.Errorf("docker argv %q is not on the read-only list", p.Argv)
	}
	return nil
}
