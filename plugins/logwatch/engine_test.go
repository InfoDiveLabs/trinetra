package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func mustRule(t *testing.T, line string) Rule {
	t.Helper()
	r, err := ParseRule(line)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func engineWith(t *testing.T, quiet time.Duration, lines ...string) *Engine {
	t.Helper()
	e := NewEngine()
	var rs []Rule
	for _, l := range lines {
		rs = append(rs, mustRule(t, l))
	}
	e.SetRules(rs, quiet)
	return e
}

func lg(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func TestFirstPollIsBaseline(t *testing.T) {
	e := engineWith(t, time.Minute, `r container=web match=ERROR`)
	if ops := e.Observe("web", lg("ERROR old", "ok"), t0); len(ops) != 0 {
		t.Fatalf("history raised %v", ops)
	}
	if got := e.TakeMatches()["r"]; got != 0 {
		t.Fatalf("baseline counted %d matches", got)
	}
}

func TestDedupAcrossPolls(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=ERROR count=2 within=10m`)
	e.Observe("web", lg("a", "b", "c"), t0)

	e.Observe("web", lg("a", "b", "c", "ERROR 1"), t0.Add(30*time.Second))
	if m := e.TakeMatches()["r"]; m != 1 {
		t.Fatalf("matches = %d, want 1", m)
	}
	// Same snapshot again, then a scrolled window: the old ERROR must not count twice.
	e.Observe("web", lg("a", "b", "c", "ERROR 1"), t0.Add(time.Minute))
	e.Observe("web", lg("b", "c", "ERROR 1", "d"), t0.Add(90*time.Second))
	if m := e.TakeMatches()["r"]; m != 0 {
		t.Fatalf("rescanned lines matched again: %d", m)
	}
	ops := e.Observe("web", lg("c", "ERROR 1", "d", "ERROR 2"), t0.Add(2*time.Minute))
	if len(ops) != 1 || ops[0].Resolve || !strings.Contains(ops[0].Body, "ERROR 1") || !strings.Contains(ops[0].Body, "ERROR 2") {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestNewCountCases(t *testing.T) {
	h := func(ss ...string) []uint64 { return hashes(ss) }
	cases := []struct {
		name      string
		prev, cur []string
		want      int
	}{
		{"no change", []string{"a", "b"}, []string{"a", "b"}, 0},
		{"appended", []string{"a", "b"}, []string{"a", "b", "c", "d"}, 2},
		{"scrolled", []string{"a", "b", "c"}, []string{"b", "c", "d"}, 1},
		{"scrolled by a lot", []string{"a", "b", "c"}, []string{"c", "d", "e", "f"}, 3},
		{"restart, disjoint", []string{"a", "b", "c"}, []string{"x", "y"}, 2},
		{"restart, shorter and sharing a first line", []string{"a", "b", "c"}, []string{"a"}, 1},
		{"cleared", []string{"a", "b"}, nil, 0},
		{"after cleared", nil, []string{"a", "b"}, 2},
		{"burst past the window", []string{"a", "b"}, []string{"x", "y", "z"}, 3},
	}
	for _, c := range cases {
		if got := newCount(h(c.prev...), h(c.cur...)); got != c.want {
			t.Errorf("%s: newCount = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestContainerRestartLogRestarts(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=ERROR`)
	e.Observe("web", lg("boot", "ERROR before", "ready"), t0)
	// Recreated container: a new, shorter log with none of the old lines.
	ops := e.Observe("web", lg("boot2", "ERROR after restart"), t0.Add(30*time.Second))
	if len(ops) != 1 || ops[0].Key != "rule.r.web" || !strings.Contains(ops[0].Body, "ERROR after restart") || strings.Contains(ops[0].Body, "before") {
		t.Fatalf("ops = %+v", ops)
	}
	if e.TakeMatches()["r"] != 1 {
		t.Fatal("restart lines not counted once")
	}
	// Cleared log then new errors are seen.
	e.Observe("web", "", t0.Add(time.Minute))
	e.Observe("web", lg("ERROR again"), t0.Add(90*time.Second))
	if e.TakeMatches()["r"] != 1 {
		t.Fatal("line after a cleared log not counted")
	}
}

func TestCountWithinWindow(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=ERROR count=3 within=1m`)
	e.Observe("web", lg("x"), t0)

	if ops := e.Observe("web", lg("x", "ERROR 1", "ERROR 2"), t0.Add(10*time.Second)); len(ops) != 0 {
		t.Fatalf("2 of 3 raised %v", ops)
	}
	// The first two age out of the 1m window before the third arrives.
	if ops := e.Observe("web", lg("x", "ERROR 1", "ERROR 2", "ERROR 3"), t0.Add(2*time.Minute)); len(ops) != 0 {
		t.Fatalf("matches outside the window counted: %v", ops)
	}
	ops := e.Observe("web", lg("ERROR 1", "ERROR 2", "ERROR 3", "ERROR 4", "ERROR 5"), t0.Add(2*time.Minute+10*time.Second))
	if len(ops) != 1 || ops[0].Severity != "warning" || !strings.Contains(ops[0].Body, "3 matches in web within 1m0s") {
		t.Fatalf("ops = %+v", ops)
	}
	if again := e.Observe("web", lg("ERROR 3", "ERROR 4", "ERROR 5", "ERROR 6"), t0.Add(2*time.Minute+20*time.Second)); len(again) != 0 {
		t.Fatalf("active alert raised twice: %v", again)
	}
}

func TestCountSplitAcrossPollsInsideWindow(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=ERROR count=3 within=5m severity=critical`)
	e.Observe("web", lg("x"), t0)
	e.Observe("web", lg("x", "ERROR 1"), t0.Add(30*time.Second))
	e.Observe("web", lg("x", "ERROR 1", "ERROR 2"), t0.Add(60*time.Second))
	ops := e.Observe("web", lg("x", "ERROR 1", "ERROR 2", "ERROR 3"), t0.Add(90*time.Second))
	if len(ops) != 1 || ops[0].Severity != "critical" || ops[0].Key != "rule.r.web" {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestQuietResolve(t *testing.T) {
	e := engineWith(t, 10*time.Minute, `r container=web match=ERROR`)
	e.Observe("web", lg("x"), t0)
	ops := e.Observe("web", lg("x", "ERROR"), t0.Add(30*time.Second))
	if len(ops) != 1 {
		t.Fatalf("raise ops = %v", ops)
	}
	if got := e.Tick(t0.Add(5 * time.Minute)); len(got) != 0 {
		t.Fatalf("resolved too early: %v", got)
	}
	// A new match restarts the quiet clock.
	e.Observe("web", lg("x", "ERROR", "ERROR"), t0.Add(8*time.Minute))
	if got := e.Tick(t0.Add(15 * time.Minute)); len(got) != 0 {
		t.Fatalf("resolved before a full quiet period after the last match: %v", got)
	}
	got := e.Tick(t0.Add(18*time.Minute + time.Second))
	if len(got) != 1 || !got[0].Resolve || got[0].Key != "rule.r.web" {
		t.Fatalf("resolve ops = %+v", got)
	}
	if len(e.Actives()) != 0 || len(e.Tick(t0.Add(time.Hour))) != 0 {
		t.Fatal("state left behind after resolve")
	}
	// The same rule can fire again.
	if ops := e.Observe("web", lg("ERROR", "ERROR", "ERROR 3"), t0.Add(time.Hour)); len(ops) != 1 {
		t.Fatalf("did not refire: %v", ops)
	}
}

func TestBodyKeepsLastFiveLines(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=E`)
	e.Observe("web", lg("x"), t0)
	var ls []string
	for i := 1; i <= 8; i++ {
		ls = append(ls, fmt.Sprintf("E%d", i))
	}
	ops := e.Observe("web", lg(append([]string{"x"}, ls...)...), t0.Add(time.Second))
	if len(ops) != 1 {
		t.Fatal(ops)
	}
	body := ops[0].Body
	if strings.Contains(body, "E3") || !strings.Contains(body, "E4") || !strings.Contains(body, "E8") || strings.Count(body, "\n") != 5 {
		t.Fatalf("body = %q", body)
	}
}

func TestGlobMatching(t *testing.T) {
	e := engineWith(t, time.Hour,
		`web container=web-* match=ERROR`,
		`exact container=db match=ERROR`,
		`any container=* match=FATAL`,
		`cls container=app-[0-9] match=ERROR`)
	narrow := engineWith(t, time.Hour, `a container=web-* match=E`, `b container=db match=E`)
	for name, want := range map[string]bool{"web-1": true, "web": false, "db": true, "db2": false, "cache": false} {
		if got := narrow.Wants(name); got != want {
			t.Errorf("Wants(%q) = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"web-1", "web", "db", "app-3", "app-x"} {
		e.Observe(name, lg("x"), t0)
	}
	hit := func(name string) map[string]bool {
		out := map[string]bool{}
		for _, op := range e.Observe(name, lg("x", "ERROR", "FATAL"), t0.Add(time.Second)) {
			out[strings.Split(op.Key, ".")[1]] = true
		}
		return out
	}
	if got := hit("web-1"); !got["web"] || got["exact"] || !got["any"] || got["cls"] {
		t.Errorf("web-1 matched %v", got)
	}
	if got := hit("web"); got["web"] || !got["any"] {
		t.Errorf("web matched %v", got)
	}
	if got := hit("db"); !got["exact"] || got["web"] {
		t.Errorf("db matched %v", got)
	}
	if got := hit("app-3"); !got["cls"] {
		t.Errorf("app-3 matched %v", got)
	}
	if got := hit("app-x"); got["cls"] {
		t.Errorf("app-x matched %v", got)
	}
}

func TestLineCapAt2KiB(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=web match=NEEDLE`)
	e.Observe("web", lg("x"), t0)
	far := strings.Repeat("a", maxLineBytes+500) + "NEEDLE"
	if ops := e.Observe("web", lg("x", far), t0.Add(time.Second)); len(ops) != 0 {
		t.Fatalf("match beyond 2 KiB was found: %v", ops)
	}
	near := "NEEDLE" + strings.Repeat("a", 5000)
	ops := e.Observe("web", lg("x", far, near), t0.Add(2*time.Second))
	if len(ops) != 1 {
		t.Fatalf("match inside the first 2 KiB missed: %v", ops)
	}
	if len(capLine(strings.Repeat("é", 2000))) > maxLineBytes {
		t.Fatal("capLine exceeds the cap")
	}
	if s := capLine(strings.Repeat("é", 2000)); s != strings.ToValidUTF8(s, "") {
		t.Fatal("capLine split a rune")
	}
}

func TestRuleChangeAndRemovalResolve(t *testing.T) {
	e := engineWith(t, time.Hour, `a container=web match=E`, `b container=web match=F`)
	e.Observe("web", lg("x"), t0)
	if ops := e.Observe("web", lg("x", "E", "F"), t0.Add(time.Second)); len(ops) != 2 {
		t.Fatalf("ops = %v", ops)
	}
	ops := e.SetRules([]Rule{mustRule(t, `a container=web match=E`), mustRule(t, `b container=web match=G`)}, time.Hour)
	if len(ops) != 1 || !ops[0].Resolve || ops[0].Key != "rule.b.web" {
		t.Fatalf("ops = %+v", ops)
	}
	ops = e.SetRules(nil, time.Hour)
	if len(ops) != 1 || ops[0].Key != "rule.a.web" {
		t.Fatalf("ops = %+v", ops)
	}
}

func TestRetainResolvesGoneContainers(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=* match=E`)
	e.Observe("web", lg("x"), t0)
	e.Observe("db", lg("x"), t0)
	e.Observe("web", lg("x", "E"), t0.Add(time.Second))
	e.Observe("db", lg("x", "E"), t0.Add(time.Second))
	ops := e.Retain(map[string]bool{"db": true})
	if len(ops) != 1 || ops[0].Key != "rule.r.web" || !ops[0].Resolve {
		t.Fatalf("ops = %+v", ops)
	}
	// A returning container is a new baseline, not a replay.
	e.Observe("web", lg("x", "E"), t0.Add(time.Minute))
	if e.TakeMatches()["r"] != 2 {
		t.Fatal("matches changed unexpectedly")
	}
	if ops := e.Observe("web", lg("x", "E"), t0.Add(2*time.Minute)); len(ops) != 0 {
		t.Fatalf("returning container replayed history: %v", ops)
	}
}

func TestRevertRetriesFailedOps(t *testing.T) {
	e := engineWith(t, time.Minute, `r container=web match=E`)
	e.Observe("web", lg("x"), t0)
	ops := e.Observe("web", lg("x", "E"), t0.Add(time.Second))
	e.Revert(ops[0])
	if again := e.Observe("web", lg("x", "E", "E"), t0.Add(2*time.Second)); len(again) != 1 {
		t.Fatalf("failed raise not retried: %v", again)
	}
	res := e.Tick(t0.Add(5 * time.Minute))
	if len(res) != 1 || !res[0].Resolve {
		t.Fatalf("res = %v", res)
	}
	e.Revert(res[0])
	if again := e.Tick(t0.Add(6 * time.Minute)); len(again) != 1 || !again[0].Resolve {
		t.Fatalf("failed resolve not retried: %v", again)
	}
}

func TestAlertKeyIsValidMetricName(t *testing.T) {
	k := alertKey("rule-1", "My_App/Web.1 (blue)"+strings.Repeat("z", 200))
	if len(k) > maxKeyLen || strings.ToLower(k) != k || strings.ContainsAny(k, "/ ()") {
		t.Fatalf("key %q", k)
	}
}

func TestGarbageLogsNeverPanic(t *testing.T) {
	e := engineWith(t, time.Hour, `r container=* match=.`)
	for _, s := range []string{"", "\n\n\n", "\x00\xff\xfe", "\r\n\r\n", strings.Repeat("\n", 10000), strings.Repeat("z", 1<<20)} {
		e.Observe("web", s, t0)
	}
}
