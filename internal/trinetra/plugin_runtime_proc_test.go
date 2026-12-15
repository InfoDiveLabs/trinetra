package trinetra

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func pluginTestRecord(t *testing.T, body string) (plugin.Installed, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "trinetra-plugin-demo")
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	rec := plugin.Installed{ID: "demo", Version: "1.0.0", Manifest: manifest.Manifest{
		ID: "demo", Name: "Demo", Version: "1.0.0",
		Binaries: []manifest.Binary{{OS: runtime.GOOS, Arch: runtime.GOARCH, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}},
	}}
	return rec, bin
}

type alertSink struct {
	mu sync.Mutex
	as []Alert
}

func (s *alertSink) add(a Alert) { s.mu.Lock(); s.as = append(s.as, a); s.mu.Unlock() }
func (s *alertSink) all() []Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Alert(nil), s.as...)
}

func stubPluginStartProc(t *testing.T, f func(rec plugin.Installed, bin, token string) (supervisedProc, error)) {
	t.Helper()
	prev := pluginStartProc
	pluginStartProc = f
	t.Cleanup(func() { pluginStartProc = prev })
}

func TestPluginCompanionCrashLoopRaisesOneInfoAlert(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		starts++
		mu.Unlock()
		p := newFakeProc()
		p.exit(errors.New("boom"))
		return p, nil
	})
	sink := &alertSink{}
	failed := make(chan string, 4)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{deliverAlert: sink.add, log: testLog(t), now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- id + ":" + reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-failed:
		if !strings.HasPrefix(got, "demo:crash loop") {
			t.Fatalf("failed = %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("breaker did not trip")
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	n := starts
	mu.Unlock()
	if n != 5 {
		t.Fatalf("starts = %d, want 5 (no 6th start)", n)
	}
	as := sink.all()
	if len(as) != 1 || as[0].Severity != SevInfo || as[0].Key != "plugin.demo.crashloop" || as[0].Kind != "fire" || as[0].Source != "plugin" {
		t.Fatalf("alerts = %+v", as)
	}
	if running, restarts := sup.Running("demo"); running || restarts != 5 {
		t.Fatalf("running=%v restarts=%d", running, restarts)
	}
	_ = sup.Stop("demo")
	_ = sup.Stop("demo")
}

func TestPluginCompanionRestartsAfterCrash(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	var procs []*fakeProc
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		defer mu.Unlock()
		p := newFakeProc()
		if len(procs) == 0 {
			p.exit(errors.New("crash"))
		}
		procs = append(procs, p)
		return p, nil
	})
	sup := newPluginSupervisor(&pluginDeps{log: testLog(t)}, func(string, string, func() bool) { t.Error("unexpected failure") })
	_ = sup.Start(rec, bin, "tok")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(procs)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	n := len(procs)
	mu.Unlock()
	if n != 2 {
		t.Fatalf("procs = %d", n)
	}
	if running, restarts := sup.Running("demo"); !running || restarts != 1 {
		t.Fatalf("running=%v restarts=%d", running, restarts)
	}
	_ = sup.Stop("demo")
	if running, _ := sup.Running("demo"); running {
		t.Fatal("still running after Stop")
	}
}

func TestPluginCompanionRefusesTamperedBinary(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	if err := os.WriteFile(bin, []byte("evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		started <- struct{}{}
		return newFakeProc(), nil
	})
	buf, _ := withJournal(t)
	sup := newPluginSupervisor(&pluginDeps{}, nil)
	_ = sup.Start(rec, bin, "tok")
	time.Sleep(150 * time.Millisecond)
	_ = sup.Stop("demo")
	select {
	case <-started:
		t.Fatal("tampered binary was started")
	default:
	}
	if !strings.Contains(buf.String(), "plugin-demo: refusing to start trinetra-plugin-demo") {
		t.Fatalf("refusal not logged: %q", buf.String())
	}
}

func TestPluginRuntimeUnitProcWaitReturnsOnFailed(t *testing.T) {
	var calls [][]string
	state := []string{"ActiveState=active\nResult=success\n", "ActiveState=failed\nResult=exit-code\n"}
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if args[0] == "show" {
			s := state[0]
			if len(state) > 1 {
				state = state[1:]
			}
			return []byte(s), nil
		}
		return nil, nil
	}}
	p, err := startUnitProc(x, "demo")
	if err != nil {
		t.Fatal(err)
	}
	p.sleep = func(time.Duration) {}
	if err := p.Wait(); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("Wait = %v", err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	joined := ""
	for _, c := range calls {
		joined += strings.Join(c, " ") + "\n"
	}
	for _, want := range []string{"systemctl restart --job-mode=fail trinetra-plugin@demo.service", "systemctl show -p ActiveState,Result,InvocationID trinetra-plugin@demo.service", "systemctl stop trinetra-plugin@demo.service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
}

func TestWritePluginUnitRefreshesStaleTemplate(t *testing.T) {
	dir := t.TempDir()
	prevT, prevD := pluginTemplateUnitPath, pluginDropInPath
	t.Cleanup(func() { pluginTemplateUnitPath, pluginDropInPath = prevT, prevD })
	pluginTemplateUnitPath = filepath.Join(dir, "trinetra-plugin@.service")
	pluginDropInPath = func(id string) string { return filepath.Join(dir, id+".d", "50-trinetra.conf") }
	if err := os.WriteFile(pluginTemplateUnitPath, []byte("[Unit]\nPartOf=trinetra.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rx := &recExec{}
	rec, bin := pluginTestRecord(t, "binary")
	if err := writePluginUnit(rx, rec, bin, "/run/h/host.sock", "/var/lib/t/token"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(pluginTemplateUnitPath)
	if string(got) != pluginrt.RenderTemplateUnit() {
		t.Fatalf("stale template kept:\n%s", got)
	}
	if !rx.ran("systemctl daemon-reload") {
		t.Fatalf("no daemon-reload after rewriting the template: %v", rx.calls)
	}
	rx.calls = nil
	if err := writePluginUnit(rx, rec, bin, "/run/h/host.sock", "/var/lib/t/token"); err != nil {
		t.Fatal(err)
	}
	if len(rx.calls) != 0 {
		t.Fatalf("unchanged units reloaded again: %v", rx.calls)
	}
}

func TestPluginRuntimeUnitProcWaitReturnsNilOnCleanStop(t *testing.T) {
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		return []byte("ActiveState=inactive\nResult=success\n"), nil
	}}
	p, _ := startUnitProc(x, "demo")
	p.sleep = func(time.Duration) {}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestPluginRuntimeStartProcPicksSystemdWhenPresent(t *testing.T) {
	prevSys, prevExec, prevDeps, prevW, prevRoot := hasSystemd, pluginExecutor, currentPluginDeps, writePluginUnitFn, pluginIsRoot
	t.Cleanup(func() {
		hasSystemd, pluginExecutor, currentPluginDeps, writePluginUnitFn, pluginIsRoot = prevSys, prevExec, prevDeps, prevW, prevRoot
	})
	hasSystemd = func() bool { return true }
	pluginIsRoot = func() bool { return true }
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierSystemd})
	rx := &recExec{}
	pluginExecutor = rx
	wrote := false
	writePluginUnitFn = func(Exec, plugin.Installed, string, string, string) error { wrote = true; return nil }
	currentPluginDeps = &pluginDeps{stateDir: t.TempDir(), hostDir: "/run/trinetra-plugins"}
	rec, bin := pluginTestRecord(t, "binary")
	if _, err := defaultPluginStartProc(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	if !wrote || !rx.ran("systemctl restart --job-mode=fail trinetra-plugin@demo.service") {
		t.Fatalf("wrote=%v calls=%v", wrote, rx.calls)
	}
}

func TestPluginRuntimeStartProcFallsBackToExecWithoutSystemd(t *testing.T) {
	prevSys, prevDeps, prevRoot, prevPrep := hasSystemd, currentPluginDeps, pluginIsRoot, pluginPrepareRuntimeDir
	t.Cleanup(func() {
		hasSystemd, currentPluginDeps, pluginIsRoot, pluginPrepareRuntimeDir = prevSys, prevDeps, prevRoot, prevPrep
	})
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	hasSystemd = func() bool { return false }
	pluginIsRoot = func() bool { return false }
	cfg := config.Default()
	cfg.Plugins.AllowUnisolated = true
	currentPluginDeps = &pluginDeps{stateDir: t.TempDir(), hostDir: "/run/trinetra-plugins", getCfg: func() *config.Config { return cfg }}
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone})
	captureAudit(t)
	rec, bin := pluginTestRecord(t, "#!/bin/sh\nexit 0\n")
	p, err := defaultPluginStartProc(rec, bin, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestPluginCompanionSpawnFailuresTripBreakerWithReason(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		return nil, errors.New("user: unknown user trinetra-plugin")
	})
	failed := make(chan string, 4)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{log: testLog(t), now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- reason })
	_ = sup.Start(rec, bin, "tok")
	if running, _ := sup.Running("demo"); running {
		t.Fatal("running before any process started")
	}
	select {
	case got := <-failed:
		if !strings.Contains(got, "unknown user trinetra-plugin") {
			t.Fatalf("reason %q lacks the spawn error", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("spawn failures never tripped the breaker")
	}
	if running, restarts := sup.Running("demo"); running || restarts != 5 {
		t.Fatalf("running=%v restarts=%d", running, restarts)
	}
	_ = sup.Stop("demo")
}

func TestPluginCompanionTamperedBinaryTripsBreaker(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	if err := os.WriteFile(bin, []byte("evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) { return newFakeProc(), nil })
	failed := make(chan string, 4)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{log: testLog(t), now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- reason })
	_ = sup.Start(rec, bin, "tok")
	select {
	case got := <-failed:
		if !strings.Contains(got, "checksum mismatch") {
			t.Fatalf("reason %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tampered binary never tripped the breaker")
	}
	_ = sup.Stop("demo")
}

func TestPrepareRuntimeDirLetsPluginUsersTraverseTheRoot(t *testing.T) {
	prev := pluginrt.SocketRoot
	t.Cleanup(func() { pluginrt.SocketRoot = prev })
	pluginrt.SocketRoot = filepath.Join(t.TempDir(), "trinetra-plugin")
	if err := prepareRuntimeDir("demo", false); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(pluginrt.SocketRoot)
	if err != nil || st.Mode().Perm() != 0o711 {
		t.Fatalf("socket root mode %v, %v; want 0711", st.Mode().Perm(), err)
	}
	st, err = os.Stat(filepath.Join(pluginrt.SocketRoot, "demo"))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("plugin dir mode %v, %v; want 0700", st.Mode().Perm(), err)
	}
}

func TestStartProcRootJailRequiresSandboxUID(t *testing.T) {
	prevRoot, prevPrep := pluginIsRoot, pluginPrepareRuntimeDir
	t.Cleanup(func() { pluginIsRoot, pluginPrepareRuntimeDir = prevRoot, prevPrep })
	pluginIsRoot = func() bool { return true }
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	if _, err := startProc(plugin.Installed{ID: "demo"}, "/bin/true", "/run/h/host.sock", "/tok", procJailRoot); err == nil || !strings.Contains(err.Error(), "sandbox uid") {
		t.Fatalf("err = %v", err)
	}
}

func lineMsgs(t *testing.T) (errlog.Logger, func() []string) {
	log, lines := errlogtest.New(t)
	seen := 0
	return log, func() []string {
		all := lines()
		var out []string
		for _, l := range all[seen:] {
			if l.Level != "INFO" {
				t.Errorf("line %q at %s, want INFO", l.Msg, l.Level)
			}
			out = append(out, l.Msg)
		}
		seen = len(all)
		return out
	}
}

func TestLineLoggerSplitsLines(t *testing.T) {
	log, got := lineMsgs(t)
	l := &lineLogger{prefix: "p: ", log: log}
	_, _ = l.Write([]byte("one\ntw"))
	_, _ = l.Write([]byte("o\r\nthree"))
	if g := got(); strings.Join(g, "|") != "p: one|p: two" {
		t.Fatalf("got %q", g)
	}
}

func TestLineLoggerSanitizesCutsAndRateLimits(t *testing.T) {
	log, got := lineMsgs(t)
	now := time.Unix(1000, 0)
	lim := &logLimiter{now: func() time.Time { return now }}
	l := &lineLogger{prefix: "p: ", log: log, lim: lim}
	_, _ = l.Write([]byte("a\x1b[31mb\tc\x00\n"))
	if g := got(); g[0] != "p: a[31mb\tc" {
		t.Fatalf("sanitize: %q", g[0])
	}
	_, _ = l.Write([]byte(strings.Repeat("x", 5000) + "\n"))
	if g := got(); len(g[0]) != len("p: ")+pluginLogMaxLine {
		t.Fatalf("line not cut: %d", len(g[0]))
	}
	for i := 0; i < 80; i++ {
		_, _ = l.Write([]byte("line\n"))
	}
	if g := got(); len(g) != pluginLogLinesPerS-2 {
		t.Fatalf("logged %d lines in the window", len(g))
	}
	now = now.Add(2 * time.Second)
	_, _ = l.Write([]byte("next\n"))
	if g := got(); len(g) != 2 || !strings.Contains(g[0], "32 lines dropped") {
		t.Fatalf("summary missing: %q", g)
	}
}

func recordingExec(answers map[string]string, calls *[]string) fakeExec {
	return fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		*calls = append(*calls, line)
		for k, v := range answers {
			if strings.HasPrefix(line, k) {
				return []byte(v), nil
			}
		}
		return nil, nil
	}}
}

func TestUnitStartRestartsWithJobModeFail(t *testing.T) {
	var calls []string
	if _, err := startUnitProc(recordingExec(nil, &calls), "demo"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls, "systemctl restart --job-mode=fail trinetra-plugin@demo.service") {
		t.Fatalf("restart must not be able to pull a start job for the daemon over a stop: %v", calls)
	}
}

func TestUnitStartSkipsWhileDaemonUnitIsStopping(t *testing.T) {
	for name, answers := range map[string]map[string]string{
		"deactivating": {"systemctl is-active trinetra.service": "deactivating\n"},
		"stop job":     {"systemctl list-jobs": "123 trinetra.service stop running\n"},
	} {
		var calls []string
		if _, err := startUnitProc(recordingExec(answers, &calls), "demo"); err == nil {
			t.Errorf("%s: want an error", name)
		}
		for _, c := range calls {
			if strings.Contains(c, "restart") {
				t.Errorf("%s: restarted the plugin unit: %v", name, calls)
			}
		}
	}
}

func TestUnitStartSkipsAfterShutdownBegan(t *testing.T) {
	markShuttingDown()
	t.Cleanup(func() { shuttingDown.Store(false) })
	var calls []string
	if _, err := startUnitProc(recordingExec(nil, &calls), "demo"); err == nil {
		t.Fatal("want an error")
	}
	if len(calls) != 0 {
		t.Fatalf("no systemctl call expected: %v", calls)
	}
}

func TestStartRefusedWhileDaemonStoppingIsNotACrash(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		starts++
		mu.Unlock()
		return nil, fmt.Errorf("wrapped: %w", errDaemonStopping)
	})
	sink := &alertSink{}
	failed := make(chan string, 4)
	d := &pluginDeps{deliverAlert: sink.add, log: testLog(t)}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- id + ":" + reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-failed:
		t.Fatalf("plugin marked failed: %s", got)
	case <-time.After(500 * time.Millisecond):
	}
	if len(sink.all()) != 0 {
		t.Fatalf("alerts: %+v", sink.all())
	}
	mu.Lock()
	n := starts
	mu.Unlock()
	if n != 1 {
		t.Fatalf("starts = %d, want 1 (supervision ends)", n)
	}
	if _, restarts := sup.Running("demo"); restarts != 0 {
		t.Fatalf("restarts = %d", restarts)
	}
	_ = sup.Stop("demo")
}
