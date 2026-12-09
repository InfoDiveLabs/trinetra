package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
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

const testProbePerm = plugin.PermHostInfo

func newProbeRig(t *testing.T, rows ...Probe) *probeRig {
	t.Helper()
	r := &probeRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: time.Unix(1_800_000_000, 0), out: []byte("ok\n")}
	oldT, oldP, oldR := probeTable, plugin.ProbePerm, probeIsRoot
	t.Cleanup(func() { probeTable, plugin.ProbePerm, probeIsRoot = oldT, oldP, oldR })
	probeTable = rows
	plugin.ProbePerm = map[string]plugin.Permission{}
	for _, row := range rows {
		plugin.ProbePerm[row.Name] = testProbePerm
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
		ProbeRead: func(path string, max int) ([]byte, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.runs++
			r.reads = append(r.reads, max)
			return r.out, r.runErr
		},
	})
	return r
}

func (r *probeRig) enable(t *testing.T, id string, perms ...plugin.Permission) {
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
	r.enable(t, "p", plugin.PermMetricsRead)
	_, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"})
	if !errors.Is(err, plugin.ErrPermissionDenied) || !strings.Contains(err.Error(), "probe host.uptime needs "+string(testProbePerm)) {
		t.Fatalf("got %v", err)
	}
	if r.count() != 0 {
		t.Fatal("ran")
	}
}

func TestUnknownProbe(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	_, err := r.h.Probe("p", plugin.ProbeRequest{Name: "nope"})
	if !errors.Is(err, plugin.ErrPermissionDenied) || !strings.Contains(err.Error(), `unknown probe "nope"`) {
		t.Fatalf("got %v", err)
	}
}

func TestProbeReturnsOutputAndExit(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.out, r.exit = []byte("bad\n"), 3
	got, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"})
	if err != nil || got.ExitCode != 3 || string(got.Output) != "bad\n" || got.Truncated || got.At != r.now.Unix() {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestProbeOutputCap(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.out = bytes.Repeat([]byte("x"), 100<<10)
	got, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"})
	if err != nil || len(got.Output) != plugin.DefaultProbeOutput || !got.Truncated {
		t.Fatalf("got %d %v %v", len(got.Output), got.Truncated, err)
	}
}

func TestProbeLineCap(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	r.out = bytes.Repeat([]byte("\n"), probeMaxLines+50)
	got, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"})
	if err != nil || bytes.Count(got.Output, []byte("\n")) > probeMaxLines || !got.Truncated {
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
		if _, err := r.h.Probe(id, plugin.ProbeRequest{Name: "host.uptime"}); err != nil {
			t.Fatal(err)
		}
	}
	if r.count() != 1 {
		t.Fatalf("runs %d", r.count())
	}
	r.mu.Lock()
	r.now = r.now.Add(11 * time.Second)
	r.mu.Unlock()
	if _, err := r.h.Probe("a", plugin.ProbeRequest{Name: "host.uptime"}); err != nil || r.count() != 2 {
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
	for _, c := range []plugin.ProbeRequest{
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
	if _, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.inst", Instance: "web"}); err != nil {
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
	_, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"})
	if !errors.Is(err, plugin.ErrNotAvailable) || !strings.Contains(err.Error(), "uptime is not available on this host") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeNeedsRoot(t *testing.T) {
	rw := row("host.uptime")
	rw.Root = true
	r := newProbeRig(t, rw)
	r.enable(t, "p", testProbePerm)
	probeIsRoot = func() bool { return false }
	if _, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, plugin.ErrNeedsRoot) || r.count() != 0 {
		t.Fatalf("got %v", err)
	}
}

func TestProbeRateAndInflight(t *testing.T) {
	r := newProbeRig(t, row("host.uptime"))
	r.enable(t, "p", testProbePerm)
	for i := 0; i < plugin.ProbeCallsPerMinute; i++ {
		if _, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, plugin.ErrRateLimited) {
		t.Fatalf("got %v", err)
	}
	r.mu.Lock()
	r.now = r.now.Add(2 * time.Minute)
	r.gate, r.enter = make(chan struct{}), make(chan struct{}, 4)
	r.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < plugin.MaxProbeInflight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"}) }()
		<-r.enter
	}
	if _, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.uptime"}); !errors.Is(err, plugin.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	close(r.gate)
	wg.Wait()
}

func TestProbeFileRow(t *testing.T) {
	r := newProbeRig(t, Probe{Name: "host.meminfo", File: "/proc/meminfo", Timeout: time.Second, MaxOut: 1000})
	r.enable(t, "p", testProbePerm)
	got, err := r.h.Probe("p", plugin.ProbeRequest{Name: "host.meminfo"})
	if err != nil || string(got.Output) != "ok\n" || len(r.reads) != 1 || r.reads[0] != 1001 {
		t.Fatalf("got %+v %v %v", got, err, r.reads)
	}
}

func TestProbeDockerRow(t *testing.T) {
	var gotArgs []string
	rw := Probe{Name: "docker.disk", Argv: []string{"system", "df"}, Docker: true, Timeout: time.Second}
	r := newProbeRig(t, rw)
	r.h.d.DockerRun = func(ctx context.Context, args ...string) ([]byte, error) { gotArgs = args; return []byte("d"), nil }
	r.enable(t, "p", testProbePerm)
	got, err := r.h.Probe("p", plugin.ProbeRequest{Name: "docker.disk"})
	if err != nil || string(got.Output) != "d" || strings.Join(gotArgs, " ") != "system df" || r.count() != 0 {
		t.Fatalf("got %+v %v %v", got, err, gotArgs)
	}
}

var probeNameRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{2,40}$`)

func TestProbeTableShape(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range probeTable {
		if !probeNameRE.MatchString(p.Name) || seen[p.Name] {
			t.Errorf("name %q", p.Name)
		}
		seen[p.Name] = true
		perm, ok := plugin.ProbePerm[p.Name]
		if !ok || plugin.InfoOf(perm).Mode != plugin.ModeRead {
			t.Errorf("%s: permission %q missing or not read", p.Name, perm)
		}
		if (len(p.Argv) == 0) == (p.File == "") {
			t.Errorf("%s: want exactly one of Argv and File", p.Name)
		}
		if len(p.Argv) > 0 && strings.Contains(p.Argv[0], "/") {
			t.Errorf("%s: argv0 has a slash", p.Name)
		}
		for _, a := range p.Argv {
			if strings.ContainsAny(a, "%{$` \t\n") {
				t.Errorf("%s: argv element %q", p.Name, a)
			}
		}
		if p.Timeout < time.Second || p.Timeout > 20*time.Second {
			t.Errorf("%s: timeout %v", p.Name, p.Timeout)
		}
		if p.MaxOut > plugin.MaxProbeOutput {
			t.Errorf("%s: max out", p.Name)
		}
		if p.Instances != nil && p.Cache < 5*time.Second {
			t.Errorf("%s: instances need cache >= 5s", p.Name)
		}
	}
	for name := range plugin.ProbePerm {
		if !seen[name] {
			t.Errorf("ProbePerm names %s without a row", name)
		}
	}
}
