package safego_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

type clock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
	step   time.Duration
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) bool {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d + c.step)
	c.mu.Unlock()
	return ctx.Err() == nil
}

func (c *clock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

type alert struct{ component, title, detail string }

type recorder struct {
	mu      sync.Mutex
	reports []safego.Panic
	alerts  []alert
}

func (r *recorder) Report(p safego.Panic) {
	r.mu.Lock()
	r.reports = append(r.reports, p)
	r.mu.Unlock()
}

func (r *recorder) Alert(component, title, detail string) {
	r.mu.Lock()
	r.alerts = append(r.alerts, alert{component, title, detail})
	r.mu.Unlock()
}

func (r *recorder) Reports() []safego.Panic {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]safego.Panic(nil), r.reports...)
}

func (r *recorder) Alerts() []alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]alert(nil), r.alerts...)
}

func setup(t *testing.T, policies map[string]safego.Policy) (*recorder, *clock) {
	t.Helper()
	safego.Reset(os.Stderr)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	r, c := &recorder{}, newClock()
	safego.Init(safego.Config{
		Ctx:      context.Background(),
		Report:   r.Report,
		Alert:    r.Alert,
		Policies: policies,
		Now:      c.Now,
		Sleep:    c.Sleep,
	})
	return r, c
}

func TestOncePanicReportedGoroutineEnds(t *testing.T) {
	r, c := setup(t, nil)
	var calls atomic.Int32
	safego.Once("jobs", func(context.Context) {
		calls.Add(1)
		panic("boom")
	})
	safego.Wait()
	reps := r.Reports()
	if len(reps) != 1 {
		t.Fatalf("reports = %d, want 1", len(reps))
	}
	p := reps[0]
	if p.Component != "jobs" || p.Value != "boom" {
		t.Fatalf("panic = %q %v", p.Component, p.Value)
	}
	if !bytes.Contains(p.Stack, []byte("goroutine")) {
		t.Fatalf("stack = %q", p.Stack)
	}
	if !strings.Contains(p.Frame, "TestOncePanicReportedGoroutineEnds") {
		t.Fatalf("frame = %q", p.Frame)
	}
	if calls.Load() != 1 || len(c.Sleeps()) != 0 || len(r.Alerts()) != 0 {
		t.Fatalf("calls %d sleeps %v alerts %v", calls.Load(), c.Sleeps(), r.Alerts())
	}
	if s := safego.Stopped(); len(s) != 0 {
		t.Fatalf("stopped = %v", s)
	}
}

func TestRestartBackoffDoubles(t *testing.T) {
	r, c := setup(t, nil)
	var calls, inflight, maxInflight atomic.Int32
	safego.Go("collector", func(context.Context) {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		if n > maxInflight.Load() {
			maxInflight.Store(n)
		}
		time.Sleep(time.Millisecond)
		if calls.Add(1) <= 4 {
			panic("again")
		}
	})
	safego.Wait()
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	if got := c.Sleeps(); !equal(got, want) {
		t.Fatalf("sleeps = %v, want %v", got, want)
	}
	if calls.Load() != 5 || maxInflight.Load() != 1 {
		t.Fatalf("calls %d max in flight %d", calls.Load(), maxInflight.Load())
	}
	if len(r.Reports()) != 4 || len(r.Alerts()) != 0 {
		t.Fatalf("reports %d alerts %v", len(r.Reports()), r.Alerts())
	}
}

func TestBackoffCapsAtFiveMinutes(t *testing.T) {
	r, c := setup(t, nil)
	c.step = 11 * time.Minute
	var calls atomic.Int32
	safego.Go("fleet", func(context.Context) {
		if calls.Add(1) <= 12 {
			panic("slow")
		}
	})
	safego.Wait()
	s := c.Sleeps()
	if len(s) != 12 {
		t.Fatalf("sleeps = %v", s)
	}
	if s[8] != 256*time.Second || s[9] != 5*time.Minute || s[11] != 5*time.Minute {
		t.Fatalf("sleeps = %v", s)
	}
	if len(r.Alerts()) != 0 || len(safego.Stopped()) != 0 || calls.Load() != 13 {
		t.Fatalf("alerts %v stopped %v calls %d", r.Alerts(), safego.Stopped(), calls.Load())
	}
}

func TestFivePanicsInTenMinutesStops(t *testing.T) {
	r, c := setup(t, nil)
	c.step = 2 * time.Minute
	var calls atomic.Int32
	safego.Go("fleet", func(context.Context) {
		calls.Add(1)
		panic("hot")
	})
	safego.Wait()
	if calls.Load() != 5 || len(c.Sleeps()) != 4 || len(r.Reports()) != 5 {
		t.Fatalf("calls %d sleeps %v reports %d", calls.Load(), c.Sleeps(), len(r.Reports()))
	}
	want := []alert{{"fleet", "component fleet stopped after repeated panics", "hot"}}
	if got := r.Alerts(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("alerts = %v", got)
	}
	if s := safego.Stopped(); len(s) != 1 || s[0] != "fleet" {
		t.Fatalf("stopped = %v", s)
	}
}

func TestFifthPanicOutsideWindowRestarts(t *testing.T) {
	r, c := setup(t, nil)
	c.step = 3 * time.Minute
	var calls atomic.Int32
	safego.Go("fleet", func(context.Context) {
		if calls.Add(1) <= 6 {
			panic("spaced")
		}
	})
	safego.Wait()
	if calls.Load() != 7 || len(r.Alerts()) != 0 || len(safego.Stopped()) != 0 {
		t.Fatalf("calls %d alerts %v stopped %v", calls.Load(), r.Alerts(), safego.Stopped())
	}
}

func TestStopPolicyStopsAtFirstPanic(t *testing.T) {
	r, c := setup(t, map[string]safego.Policy{"control": safego.Stop})
	var calls atomic.Int32
	safego.Go("control", func(context.Context) {
		calls.Add(1)
		panic("accept")
	})
	safego.Wait()
	want := []alert{{"control", "component control stopped after a panic", "accept"}}
	if got := r.Alerts(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("alerts = %v", got)
	}
	if calls.Load() != 1 || len(c.Sleeps()) != 0 || len(r.Reports()) != 1 {
		t.Fatalf("calls %d sleeps %v reports %d", calls.Load(), c.Sleeps(), len(r.Reports()))
	}
	if s := safego.Stopped(); len(s) != 1 || s[0] != "control" {
		t.Fatalf("stopped = %v", s)
	}
}

func TestSecondStopOfComponentDoesNotAlertAgain(t *testing.T) {
	r, _ := setup(t, map[string]safego.Policy{"control": safego.Stop})
	captureLog(t)
	for range 3 {
		safego.Go("control", func(context.Context) { panic("accept") })
	}
	safego.Wait()
	if n := len(r.Reports()); len(r.Alerts()) != 1 || n < 1 || n > 3 {
		t.Fatalf("alerts %v reports %d", r.Alerts(), len(r.Reports()))
	}
}

func TestHotPanicLoopFoldsAndStops(t *testing.T) {
	safego.Reset(os.Stderr)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	c := newClock()
	dir := t.TempDir()
	j := errlog.Open(errlog.Options{Dir: dir, Host: "h", Version: "v", Now: c.Now, Stderr: io.Discard})
	h := errlog.NewHandler(io.Discard, j)
	r := &recorder{}
	safego.Init(safego.Config{
		Ctx:    context.Background(),
		Report: func(p safego.Panic) { errlog.NewLogger(h, p.Component).Panic(p.Value, p.Stack, p.Frame) },
		Alert:  r.Alert,
		Now:    c.Now,
		Sleep:  c.Sleep,
	})
	var calls atomic.Int32
	safego.Go("collector", func(context.Context) {
		calls.Add(1)
		panic("always")
	})
	safego.Wait()
	j.Close()
	f, err := os.Open(filepath.Join(dir, errlog.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		lines++
	}
	if lines < 1 || lines > 2 {
		t.Fatalf("journal lines = %d, want 1 or 2", lines)
	}
	if len(r.Alerts()) != 1 || calls.Load() != 5 {
		t.Fatalf("alerts %v calls %d", r.Alerts(), calls.Load())
	}
}

func TestAlertPanicDoesNotRecurse(t *testing.T) {
	safego.Reset(io.Discard)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	var errOut syncBuffer
	safego.Reset(&errOut)
	r := &recorder{}
	var alerts atomic.Int32
	safego.Init(safego.Config{
		Report:   r.Report,
		Alert:    func(string, string, string) { alerts.Add(1); panic("alert broke") },
		Policies: map[string]safego.Policy{"control": safego.Stop},
	})
	safego.Go("control", func(context.Context) { panic("accept") })
	safego.Wait()
	if len(r.Reports()) != 1 || alerts.Load() != 1 {
		t.Fatalf("reports %d alerts %d", len(r.Reports()), alerts.Load())
	}
	if !strings.Contains(errOut.String(), "alert broke") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestReportPanicStillAppliesPolicy(t *testing.T) {
	var errOut syncBuffer
	safego.Reset(&errOut)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	r := &recorder{}
	safego.Init(safego.Config{
		Report:   func(safego.Panic) { panic("report broke") },
		Alert:    r.Alert,
		Policies: map[string]safego.Policy{"control": safego.Stop},
	})
	safego.Go("control", func(context.Context) { panic("accept") })
	safego.Wait()
	out := errOut.String()
	if len(r.Alerts()) != 1 || !strings.Contains(out, "report broke") {
		t.Fatalf("alerts %v stderr %q", r.Alerts(), out)
	}
	if !strings.Contains(out, "panic in control: accept\n") || !strings.Contains(out, "goroutine") {
		t.Fatalf("original panic lost: %q", out)
	}
}

type logged struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logged) Enabled(context.Context, slog.Level) bool { return true }

func (l *logged) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	l.msgs = append(l.msgs, r.Message)
	l.mu.Unlock()
	return nil
}

func (l *logged) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logged) WithGroup(string) slog.Handler      { return l }

func (l *logged) Count(msg string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, m := range l.msgs {
		if m == msg {
			n++
		}
	}
	return n
}

func captureLog(t *testing.T) *logged {
	t.Helper()
	l := &logged{}
	prev := slog.Default()
	slog.SetDefault(slog.New(l))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return l
}

func TestStoppedComponentNeverRunsAgain(t *testing.T) {
	r, _ := setup(t, map[string]safego.Policy{"control": safego.Stop})
	l := captureLog(t)
	var calls atomic.Int32
	fn := func(context.Context) {
		calls.Add(1)
		panic("accept")
	}
	safego.Go("control", fn)
	safego.Wait()
	safego.Go("control", fn)
	safego.Go("control", fn)
	safego.Wait()
	if calls.Load() != 1 || len(r.Alerts()) != 1 || len(r.Reports()) != 1 {
		t.Fatalf("calls %d alerts %v reports %d", calls.Load(), r.Alerts(), len(r.Reports()))
	}
	if n := l.Count("component control is stopped; not starting"); n != 1 {
		t.Fatalf("not-starting records = %d, want 1", n)
	}
}

func TestOnceRunsOnStoppedComponent(t *testing.T) {
	r, _ := setup(t, map[string]safego.Policy{"control": safego.Stop})
	l := captureLog(t)
	safego.Go("control", func(context.Context) { panic("accept") })
	safego.Wait()
	ran := make(chan struct{})
	safego.Once("control", func(context.Context) { close(ran) })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Once did not run on a stopped component")
	}
	safego.Wait()
	if len(r.Alerts()) != 1 || l.Count("component control is stopped; not starting") != 0 {
		t.Fatalf("alerts %v logged %v", r.Alerts(), l.msgs)
	}
}

func TestRestartAfterStopByOtherLoopDoesNotRun(t *testing.T) {
	r, _ := setup(t, nil)
	captureLog(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	safego.Go("fleet", func(context.Context) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		panic("hot")
	})
	<-started
	safego.Go("fleet", func(context.Context) { panic("other") })
	for len(r.Alerts()) == 0 {
		time.Sleep(time.Millisecond)
	}
	close(release)
	safego.Wait()
	if calls.Load() != 1 || len(r.Alerts()) != 1 {
		t.Fatalf("calls %d alerts %v", calls.Load(), r.Alerts())
	}
}

func TestGoexitAppliesPolicy(t *testing.T) {
	r, _ := setup(t, map[string]safego.Policy{"control": safego.Stop})
	l := captureLog(t)
	safego.Go("control", func(context.Context) { runtime.Goexit() })
	safego.Wait()
	if l.Count("component control exited unexpectedly") != 1 {
		t.Fatalf("logged = %v", l.msgs)
	}
	if got := r.Alerts(); len(got) != 1 || got[0].title != "component control stopped after a panic" {
		t.Fatalf("alerts = %v", got)
	}
	if s := safego.Stopped(); len(s) != 1 || s[0] != "control" {
		t.Fatalf("stopped = %v", s)
	}
}

func TestGoexitRestarts(t *testing.T) {
	r, c := setup(t, nil)
	l := captureLog(t)
	var calls atomic.Int32
	safego.Go("collector", func(context.Context) {
		if calls.Add(1) <= 4 {
			runtime.Goexit()
		}
	})
	safego.Wait()
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	if got := c.Sleeps(); !equal(got, want) || calls.Load() != 5 {
		t.Fatalf("sleeps %v calls %d", got, calls.Load())
	}
	if l.Count("component collector exited unexpectedly") != 4 || len(r.Alerts()) != 0 {
		t.Fatalf("logged %v alerts %v", l.msgs, r.Alerts())
	}
}

func TestNilPanicUnderPanicnilStops(t *testing.T) {
	t.Setenv("GODEBUG", "panicnil=1")
	r, _ := setup(t, nil)
	l := captureLog(t)
	var calls atomic.Int32
	safego.Go("fleet", func(context.Context) {
		calls.Add(1)
		panic(nil)
	})
	safego.Wait()
	if calls.Load() != 5 || l.Count("component fleet exited unexpectedly") != 5 {
		t.Fatalf("calls %d logged %v", calls.Load(), l.msgs)
	}
	if got := r.Alerts(); len(got) != 1 || got[0].title != "component fleet stopped after repeated panics" {
		t.Fatalf("alerts = %v", got)
	}
}

func TestNormalReturnDoesNotRestart(t *testing.T) {
	r, c := setup(t, nil)
	var calls atomic.Int32
	safego.Go("collector", func(context.Context) { calls.Add(1) })
	safego.Wait()
	if calls.Load() != 1 || len(c.Sleeps()) != 0 || len(r.Reports()) != 0 {
		t.Fatalf("calls %d sleeps %v reports %d", calls.Load(), c.Sleeps(), len(r.Reports()))
	}
}

func TestCancelEndsBackoff(t *testing.T) {
	safego.Reset(os.Stderr)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{}
	slept := make(chan struct{})
	safego.Init(safego.Config{Ctx: ctx, Report: r.Report, Alert: r.Alert})
	var calls atomic.Int32
	safego.Go("collector", func(context.Context) {
		if calls.Add(1) == 1 {
			close(slept)
		}
		panic("x")
	})
	<-slept
	time.Sleep(20 * time.Millisecond)
	cancel()
	done := make(chan struct{})
	go func() { safego.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not end the backoff")
	}
	if calls.Load() != 1 || len(r.Alerts()) != 0 {
		t.Fatalf("calls %d alerts %v", calls.Load(), r.Alerts())
	}
}

func TestPanicAfterCancelDoesNotRestart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	safego.Reset(os.Stderr)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	r, c := &recorder{}, newClock()
	safego.Init(safego.Config{Ctx: ctx, Report: r.Report, Alert: r.Alert, Now: c.Now, Sleep: func(context.Context, time.Duration) bool { return true }})
	var calls atomic.Int32
	safego.Go("collector", func(context.Context) {
		calls.Add(1)
		cancel()
		panic("x")
	})
	safego.Wait()
	if calls.Load() != 1 || len(r.Reports()) != 1 {
		t.Fatalf("calls %d reports %d", calls.Load(), len(r.Reports()))
	}
}

func TestCatchRunsAfter(t *testing.T) {
	r, _ := setup(t, nil)
	var got any
	func() {
		defer safego.Catch("notifier", func(v any) { got = v })
		panic("send")
	}()
	if got != "send" {
		t.Fatalf("after got %v", got)
	}
	reps := r.Reports()
	if len(reps) != 1 || reps[0].Component != "notifier" || !strings.Contains(reps[0].Frame, "TestCatchRunsAfter") {
		t.Fatalf("reports = %+v", reps)
	}
}

func TestCatchWithoutPanicIsSilent(t *testing.T) {
	r, _ := setup(t, nil)
	called := false
	func() {
		defer safego.Catch("notifier", func(any) { called = true })
	}()
	func() {
		defer safego.Catch("notifier", nil)
	}()
	if called || len(r.Reports()) != 0 {
		t.Fatalf("called %v reports %d", called, len(r.Reports()))
	}
}

func TestCatchNilAfter(t *testing.T) {
	r, _ := setup(t, nil)
	func() {
		defer safego.Catch("jobs", nil)
		var m map[string]int
		m["x"] = 1
	}()
	if reps := r.Reports(); len(reps) != 1 || !strings.Contains(reps[0].Frame, "TestCatchNilAfter") {
		t.Fatalf("reports = %+v", reps)
	}
}

func TestBeforeInitReportsToStderr(t *testing.T) {
	var errOut syncBuffer
	safego.Reset(&errOut)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	safego.Once("jobs", func(context.Context) { panic("early") })
	safego.Wait()
	out := errOut.String()
	if !strings.HasPrefix(out, "panic in jobs: early\n") || !strings.Contains(out, "goroutine") {
		t.Fatalf("stderr = %q", out)
	}
}

func TestInitTwicePanics(t *testing.T) {
	setup(t, nil)
	defer func() {
		if recover() == nil {
			t.Fatal("second Init did not panic")
		}
	}()
	safego.Init(safego.Config{})
}

func TestPoliciesCopied(t *testing.T) {
	safego.Reset(os.Stderr)
	t.Cleanup(func() { safego.Reset(os.Stderr) })
	pol := map[string]safego.Policy{"control": safego.Stop}
	r := &recorder{}
	safego.Init(safego.Config{Report: r.Report, Alert: r.Alert, Policies: pol})
	pol["control"] = safego.Restart
	safego.Go("control", func(context.Context) { panic("x") })
	safego.Wait()
	if len(r.Alerts()) != 1 {
		t.Fatalf("alerts = %v", r.Alerts())
	}
}

func equal(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
