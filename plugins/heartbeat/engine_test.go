package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const testSecret = "0123456789abcdef-secret"

type fakeSink struct {
	mu       sync.Mutex
	raised   []string
	bodies   map[string]string
	resolved []string
	pubs     []map[string]float64
	failRise bool
}

func (s *fakeSink) Publish(ts int64, m map[string]float64) (pluginsdk.PublishResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := map[string]float64{}
	for k, v := range m {
		cp[k] = v
	}
	s.pubs = append(s.pubs, cp)
	return pluginsdk.PublishResponse{}, nil
}

func (s *fakeSink) RaiseAlert(key, sev, title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failRise {
		return fmt.Errorf("host down")
	}
	if s.bodies == nil {
		s.bodies = map[string]string{}
	}
	s.raised = append(s.raised, key)
	s.bodies[key] = body
	return nil
}

func (s *fakeSink) ResolveAlert(key, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolved = append(s.resolved, key)
	return nil
}

func (s *fakeSink) Logf(level, format string, args ...any) {}

func (s *fakeSink) last() map[string]float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pubs) == 0 {
		return nil
	}
	return s.pubs[len(s.pubs)-1]
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func newTestEngine(t *testing.T, path string, clk *clock, lines ...string) (*Engine, *fakeSink) {
	t.Helper()
	sink := &fakeSink{}
	e := NewEngine(sink, clk.now, path)
	e.Apply(parseAll(t, lines...), testSecret)
	return e, sink
}

func parseAll(t *testing.T, lines ...string) []Check {
	t.Helper()
	var cs []Check
	for _, l := range lines {
		c, err := ParseCheck(l)
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, c)
	}
	return cs
}

func ping(e *Engine, name string, kind PingKind, exit int, out string) bool {
	return e.Ping(Token(testSecret, name), kind, exit, out)
}

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

func TestLateDetectionEvery(t *testing.T) {
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, "a every=1h grace=10m")

	clk.add(69 * time.Minute)
	e.Evaluate()
	if len(sink.raised) != 0 || e.Rows()[0].Status != "new" {
		t.Fatalf("raised early: %v status %s", sink.raised, e.Rows()[0].Status)
	}
	clk.add(2 * time.Minute)
	e.Evaluate()
	e.Evaluate()
	if count(sink.raised, "check.a.late") != 1 || e.Rows()[0].Status != "late" {
		t.Fatalf("raised %v status %s", sink.raised, e.Rows()[0].Status)
	}
	if sink.last()["check.a.up"] != 0 {
		t.Fatalf("up series %v", sink.last())
	}

	ping(e, "a", PingSuccess, 0, "")
	if count(sink.resolved, "check.a.late") != 1 || sink.last()["check.a.up"] != 1 || e.Rows()[0].Status != "up" {
		t.Fatalf("resolved %v last %v", sink.resolved, sink.last())
	}

	clk.add(59 * time.Minute)
	e.Evaluate()
	if len(sink.raised) != 1 {
		t.Fatalf("raised again inside the period: %v", sink.raised)
	}
	clk.add(12 * time.Minute)
	e.Evaluate()
	if count(sink.raised, "check.a.late") != 2 {
		t.Fatalf("not late again after a missed period: %v", sink.raised)
	}
}

func TestLateDetectionCron(t *testing.T) {
	clk := &clock{time.Date(2026, 1, 1, 2, 0, 5, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, `n cron="0 2 * * *" grace=5m`)
	ping(e, "n", PingSuccess, 0, "")
	clk.t = time.Date(2026, 1, 2, 2, 4, 0, 0, time.UTC)
	e.Evaluate()
	if len(sink.raised) != 0 {
		t.Fatalf("late inside grace: %v", sink.raised)
	}
	clk.t = time.Date(2026, 1, 2, 2, 6, 0, 0, time.UTC)
	e.Evaluate()
	if count(sink.raised, "check.n.late") != 1 {
		t.Fatalf("raised %v", sink.raised)
	}
	ping(e, "n", PingSuccess, 0, "")
	clk.t = time.Date(2026, 1, 3, 2, 3, 0, 0, time.UTC)
	e.Evaluate()
	if count(sink.raised, "check.n.late") != 1 || count(sink.resolved, "check.n.late") != 1 {
		t.Fatalf("raised %v resolved %v", sink.raised, sink.resolved)
	}
}

func TestLateCronAcrossDST(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	clk := &clock{time.Date(2026, 3, 7, 2, 30, 5, 0, ny)}
	e, sink := newTestEngine(t, "", clk, `n cron="30 2 * * *" tz=America/New_York grace=5m`)
	ping(e, "n", PingSuccess, 0, "")
	clk.t = time.Date(2026, 3, 8, 3, 34, 0, 0, ny)
	e.Evaluate()
	if len(sink.raised) != 0 {
		t.Fatalf("late before the shifted run plus grace: %v", sink.raised)
	}
	clk.t = time.Date(2026, 3, 8, 3, 36, 0, 0, ny)
	e.Evaluate()
	if count(sink.raised, "check.n.late") != 1 {
		t.Fatalf("raised %v", sink.raised)
	}
}

func TestFailPings(t *testing.T) {
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, "a every=1h grace=10m")
	ping(e, "a", PingFail, 1, "disk full\nboom")
	if count(sink.raised, "check.a.failed") != 1 || !strings.Contains(sink.bodies["check.a.failed"], "disk full") {
		t.Fatalf("raised %v bodies %v", sink.raised, sink.bodies)
	}
	if r := e.Rows()[0]; r.Status != "failed" || r.Output != "disk full\nboom" || sink.last()["check.a.up"] != 0 {
		t.Fatalf("row %+v last %v", r, sink.last())
	}
	ping(e, "a", PingFail, 2, "again")
	if count(sink.raised, "check.a.failed") != 1 {
		t.Fatalf("duplicate raise: %v", sink.raised)
	}
	ping(e, "a", PingSuccess, 0, "")
	if count(sink.resolved, "check.a.failed") != 1 || e.Rows()[0].Status != "up" {
		t.Fatalf("resolved %v", sink.resolved)
	}
	ping(e, "a", PingSuccess, 5, "exit five")
	if e.Rows()[0].Status != "failed" || e.Rows()[0].Exit != 5 {
		t.Fatalf("nonzero exit not a failure: %+v", e.Rows()[0])
	}
}

func TestDurationFromStart(t *testing.T) {
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, "a every=1h")
	ping(e, "a", PingStart, 0, "")
	if _, ok := sink.last()["check.a.duration_s"]; ok {
		t.Fatal("duration published on start")
	}
	clk.add(90 * time.Second)
	ping(e, "a", PingSuccess, 0, "")
	if got := sink.last()["check.a.duration_s"]; got != 90 {
		t.Fatalf("duration %v", sink.last())
	}
	clk.add(time.Minute)
	ping(e, "a", PingSuccess, 0, "")
	if _, ok := sink.last()["check.a.duration_s"]; ok {
		t.Fatal("duration published without a start ping")
	}
}

func TestUnknownToken(t *testing.T) {
	clk := &clock{time.Now()}
	e, _ := newTestEngine(t, "", clk, "a every=1h")
	for _, tok := range []string{"", "nope", Token(testSecret, "b"), Token("other-secret-other-1", "a"), Token(testSecret, "a")[:23]} {
		if e.Ping(tok, PingSuccess, 0, "") {
			t.Errorf("token %q accepted", tok)
		}
	}
}

func TestRestartRestoresState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, _ := newTestEngine(t, path, clk, "a every=1h grace=10m", "b every=1h grace=10m")
	ping(e, "a", PingSuccess, 0, "backup ok")
	ping(e, "b", PingFail, 3, "bad")
	clk.add(2 * time.Hour)
	e.Evaluate()
	before := e.Rows()

	e2, sink2 := newTestEngine(t, path, clk, "a every=1h grace=10m", "b every=1h grace=10m")
	after := e2.Rows()
	for i := range before {
		if before[i].Status != after[i].Status || !before[i].LastPing.Equal(after[i].LastPing) || before[i].Output != after[i].Output || before[i].Exit != after[i].Exit {
			t.Fatalf("row %d changed: %+v -> %+v", i, before[i], after[i])
		}
	}
	e2.Evaluate()
	if len(sink2.raised) != 0 {
		t.Fatalf("restart re-raised: %v", sink2.raised)
	}
	ping(e2, "a", PingSuccess, 0, "")
	ping(e2, "b", PingSuccess, 0, "")
	if count(sink2.resolved, "check.a.late") != 1 || count(sink2.resolved, "check.b.failed") != 1 || count(sink2.resolved, "check.b.late") != 1 {
		t.Fatalf("alerts raised before restart were not resolved: %v", sink2.resolved)
	}
}

func TestNewCheckBaselineSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	newTestEngine(t, path, clk, "a every=1h grace=10m")
	clk.add(2 * time.Hour)
	e, sink := newTestEngine(t, path, clk, "a every=1h grace=10m")
	e.Evaluate()
	if count(sink.raised, "check.a.late") != 1 {
		t.Fatalf("baseline reset by restart: %v", sink.raised)
	}
}

func TestRemovedCheckResolvesAndForgets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, path, clk, "a every=1h", "b every=1h")
	ping(e, "a", PingFail, 1, "x")
	e.Apply(parseAll(t, "b every=1h"), testSecret)
	if count(sink.resolved, "check.a.failed") != 1 || len(e.Rows()) != 1 {
		t.Fatalf("resolved %v rows %v", sink.resolved, e.Rows())
	}
	if ping(e, "a", PingSuccess, 0, "") {
		t.Fatal("removed check still accepts pings")
	}
}

func TestFailedRaiseRetried(t *testing.T) {
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, "a every=1h grace=1m")
	sink.failRise = true
	clk.add(2 * time.Hour)
	e.Evaluate()
	sink.failRise = false
	e.Evaluate()
	if count(sink.raised, "check.a.late") != 1 {
		t.Fatalf("raised %v", sink.raised)
	}
}

func TestCorruptStateIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	for _, content := range []string{"", "{", "[]", "null", "\x00\xff", `{"checks":{"a":{"last_success":"not a time"}}}`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		clk := &clock{time.Now()}
		e, _ := newTestEngine(t, path, clk, "a every=1h")
		if len(e.Rows()) != 1 || e.Rows()[0].Status != "new" {
			t.Fatalf("content %q: rows %+v", content, e.Rows())
		}
	}
}

func TestOutputCappedAndSanitised(t *testing.T) {
	clk := &clock{time.Now()}
	e, _ := newTestEngine(t, "", clk, "a every=1h")
	ping(e, "a", PingFail, 1, strings.Repeat("é", maxOutput))
	out := e.Rows()[0].Output
	if len(out) > maxOutput {
		t.Fatalf("output %d bytes", len(out))
	}
	ping(e, "a", PingFail, 1, "ok\xff\xfe\x00tail")
	if o := e.Rows()[0].Output; strings.ContainsAny(o, "\xff\x00") {
		t.Fatalf("output %q", o)
	}
}
