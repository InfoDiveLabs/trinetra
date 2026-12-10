package trinetra

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

type lockedLogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func withJournal(t *testing.T) (*lockedLogBuf, *errlog.Journal) {
	t.Helper()
	buf := &lockedLogBuf{}
	j := errlog.Open(errlog.Options{Dir: t.TempDir()})
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	errlog.Setup(buf, j)
	t.Cleanup(func() {
		j.Close()
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	return buf, j
}

func flushedRecords(t *testing.T, j *errlog.Journal) []errlog.Record {
	t.Helper()
	j.Flush(2 * time.Second)
	var out []errlog.Record
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { out = append(out, r); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

func testLog(t *testing.T) errlog.Logger {
	l, _ := errlogtest.New(t)
	return l
}

var testSafegoOnce sync.Once

func initTestSafego() {
	testSafegoOnce.Do(func() {
		c := safegoConfig(context.Background())
		c.Sleep = func(context.Context, time.Duration) bool { return true }
		safego.Init(c)
	})
}

func runFiveSites(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, loadErr := config.Load(bad)
	if loadErr == nil {
		t.Fatal("corrupt config loaded")
	}
	good := filepath.Join(dir, "missing.json")
	prevCfg := cfgPath
	t.Cleanup(func() { cfgPath = prevCfg })

	var want strings.Builder

	if _, err := reloadOnHUP(bad, func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	want.WriteString("config reload skipped: " + loadErr.Error() + "\n")

	cfgPath = good
	hup := make(chan os.Signal, 1)
	hup <- os.Interrupt
	close(hup)
	reloadLoop(hup, func(*config.Config) error { return errors.New("boom") })
	want.WriteString("config reload failed: boom\n")

	if c := loadDaemonConfig(bad); c == nil {
		t.Fatal("nil config")
	}
	want.WriteString("config load failed, using defaults: " + loadErr.Error() + "\n")

	c := config.Default()
	cc := config.ChannelConfig{Name: "broken", Type: "no-such-type"}
	c.Channels = []config.ChannelConfig{cc}
	_, chErr := buildNotifier(cc, c)
	if chErr == nil {
		t.Fatal("broken channel built")
	}
	channelsFromConfig(c)
	want.WriteString(`channel "broken": ` + chErr.Error() + "; skipping\n")

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNTIME_DIRECTORY", filepath.Join(file, "run"))
	_, _, _, sockErr := serveControlSocket(nil)
	if sockErr == nil {
		t.Fatal("control socket started under a file")
	}
	if _, _, _, ok := startControl(nil); ok {
		t.Fatal("startControl reported success")
	}
	want.WriteString("control socket: failed to start, continuing without it: " + sockErr.Error() + "\n")
	return want.String()
}

func TestDaemonLogLinesUnchanged(t *testing.T) {
	buf, _ := withJournal(t)
	want := runFiveSites(t)
	if got := buf.String(); got != want {
		t.Fatalf("stderr changed:\n got %q\nwant %q", got, want)
	}
}

func TestWarnLinesReachJournal(t *testing.T) {
	_, j := withJournal(t)
	runFiveSites(t)
	byComponent := map[string]int{}
	for _, r := range flushedRecords(t, j) {
		byComponent[r.Component]++
	}
	if byComponent["config"] != 4 || byComponent["control"] != 1 || len(byComponent) != 2 {
		t.Fatalf("records by component = %v, want config 4 and control 1", byComponent)
	}
}

func TestComponentStoppedAlert(t *testing.T) {
	withJournal(t)
	initTestSafego()
	alog := NewAlertLog(filepath.Join(t.TempDir(), "alertlog.jsonl"))
	q := NewNotifierQueue(NewDispatcher(nil, time.Second), 8)
	sink := func(a Alert) { enqueueAndLog(alog, newEventBus(), q, a, false) }
	daemonAlerts.Store(&sink)
	t.Cleanup(func() { daemonAlerts.Store(nil) })

	var runs atomic.Int32
	safego.Go("collector", func(context.Context) {
		runs.Add(1)
		panic("collector boom")
	})
	deadline := time.Now().Add(10 * time.Second)
	var evs []AlertEvent
	for time.Now().Before(deadline) {
		evs, _ = alog.AlertEventsSince(0)
		if len(evs) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	evs, _ = alog.AlertEventsSince(0)
	if len(evs) != 1 {
		t.Fatalf("alerts = %+v, want exactly one", evs)
	}
	if evs[0].Key != "component.collector.stopped" || evs[0].Severity != SevWarning.String() || evs[0].Source != "daemon" {
		t.Fatalf("alert = %+v", evs[0])
	}
	if n := runs.Load(); n != 5 {
		t.Fatalf("collector ran %d times, want 5", n)
	}
}

func TestStoppedAlertBodyRedactedAndCapped(t *testing.T) {
	secret := "password=hunter2-very-secret"
	a := componentStoppedAlert("x", "component x stopped after a panic", secret+" "+strings.Repeat("é", 2000), time.Unix(5, 0))
	if strings.Contains(a.Body, "hunter2") {
		t.Fatalf("body leaks the secret: %q", a.Body)
	}
	if len(a.Body) > alertDetailMax+len("…") {
		t.Fatalf("body is %d bytes, cap %d", len(a.Body), alertDetailMax)
	}
	if !strings.HasSuffix(a.Body, "…") || !strings.HasPrefix(a.Body, "password=[redacted]") {
		t.Fatalf("body = %q", a.Body)
	}
	if !utf8.ValidString(a.Body) {
		t.Fatalf("body is not valid UTF-8: %q", a.Body)
	}
	if a.Key != "component.x.stopped" || a.Severity != SevWarning || a.Kind != "fire" || a.Source != "daemon" || a.Time != 5 {
		t.Fatalf("alert = %+v", a)
	}
}

func TestNotifierPanicRecorded(t *testing.T) {
	_, j := withJournal(t)
	initTestSafego()
	panicky := &fakeNotifier{name: "panicky", panics: true}
	d := NewDispatcher([]Channel{allowAllChannel(panicky)}, time.Second)
	res := d.Dispatch(Alert{Key: "swap", Kind: "fire"}, false)
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), "notifier panicky panicked: boom: panicky") {
		t.Fatalf("results = %+v", res)
	}
	var found bool
	for _, r := range flushedRecords(t, j) {
		if r.Component == "notifier" && r.Stack != "" && strings.Contains(r.Msg, "boom: panicky") {
			found = true
		}
	}
	if !found {
		t.Fatal("no journal record for the notifier panic")
	}
}

func TestStartErrorJournalWarnsOnCrashOutputFailure(t *testing.T) {
	state := t.TempDir()
	dir := errlog.Dir(state)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(state, "elsewhere"), filepath.Join(dir, "crash-output-trinetra.txt")); err != nil {
		t.Fatal(err)
	}
	prevErr := stderr
	buf := &lockedLogBuf{}
	stderr = buf
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	j := startErrorJournal(state, nil)
	t.Cleanup(func() {
		j.Close()
		stderr = prevErr
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	if j == nil {
		t.Fatal("nil journal")
	}
	out := buf.String()
	if !strings.Contains(out, "crash output: adopt failed:") || !strings.Contains(out, "crash output: arm failed:") {
		t.Fatalf("stderr = %q", out)
	}
	if _, err := os.Lstat(filepath.Join(state, "elsewhere")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink target was created: %v", err)
	}
}
