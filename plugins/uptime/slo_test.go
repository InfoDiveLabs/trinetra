package main

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var sloPerms = append(append([]manifest.Permission(nil), perms...), manifest.PermMetricsRead)

var t0 = time.Unix(1_800_000_000, 0)

func upPt(ago time.Duration, v float64) pluginsdk.SeriesPoint {
	return pluginsdk.SeriesPoint{TS: t0.Add(-ago).Unix(), Min: v, Avg: v, Max: v}
}

func TestParseSLOOptions(t *testing.T) {
	c, err := ParseCheck("http https://a.test name=w slo=99.9")
	if err != nil || c.SLO != 99.9 || c.SLOWindow != 30*24*time.Hour {
		t.Fatalf("default window: %+v %v", c, err)
	}
	c, err = ParseCheck("tcp a.test:1 slo_window=7d slo=99")
	if err != nil || c.SLO != 99 || c.SLOWindow != 7*24*time.Hour {
		t.Fatalf("explicit window: %+v %v", c, err)
	}
	for _, w := range []string{"1d", "90d", "24h", "2160h"} {
		if _, err := ParseCheck("tcp a.test:1 slo=99 slo_window=" + w); err != nil {
			t.Errorf("slo_window=%s: %v", w, err)
		}
	}
	c, err = ParseCheck("tcp a.test:1")
	if err != nil || c.SLO != 0 || c.SLOWindow != 0 {
		t.Fatalf("no slo must leave fields zero: %+v %v", c, err)
	}
}

func TestParseSLOErrors(t *testing.T) {
	for _, tc := range []struct{ line, col, msg string }{
		{"tcp a.test:1 slo=0", "col 14", "between 0 and 100"},
		{"tcp a.test:1 slo=100", "col 14", "between 0 and 100"},
		{"tcp a.test:1 slo=-5", "col 14", "between 0 and 100"},
		{"tcp a.test:1 slo=abc", "col 14", "number"},
		{"tcp a.test:1 slo=NaN", "col 14", "between 0 and 100"},
		{"tcp a.test:1 slo=Inf", "col 14", "between 0 and 100"},
		{"tcp a.test:1 slo=", "col 14", "must not be empty"},
		{"tcp a.test:1 slo=99 slo_window=12h", "col 21", "1d to 90d"},
		{"tcp a.test:1 slo=99 slo_window=91d", "col 21", "1d to 90d"},
		{"tcp a.test:1 slo=99 slo_window=soon", "col 21", "duration"},
		{"tcp a.test:1 slo_window=7d", "col 14", "needs slo="},
		{"domain example.com slo=99", "col 20", "domain"},
	} {
		_, err := ParseCheck(tc.line)
		if err == nil {
			t.Errorf("%q: no error", tc.line)
			continue
		}
		if !strings.Contains(err.Error(), tc.col+":") || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%q: error %q, want %s and %q", tc.line, err, tc.col, tc.msg)
		}
	}
}

func TestSLOThresholdsMatchSREWorkbook(t *testing.T) {
	if FastBurn != 14.4 || FastLong != time.Hour || FastShort != 5*time.Minute {
		t.Fatalf("fast = %v over %v and %v", FastBurn, FastLong, FastShort)
	}
	if SlowBurn != 6 || SlowLong != 6*time.Hour || SlowShort != 30*time.Minute {
		t.Fatalf("slow = %v over %v and %v", SlowBurn, SlowLong, SlowShort)
	}
	const month = 30 * 24 * time.Hour
	if got := FastBurn * float64(FastLong) / float64(month); math.Abs(got-0.02) > 1e-9 {
		t.Errorf("fast spends %.4f of a 30d budget", got)
	}
	if got := SlowBurn * float64(SlowLong) / float64(month); math.Abs(got-0.05) > 1e-9 {
		t.Errorf("slow spends %.4f of a 30d budget", got)
	}
}

func TestSLOCountGapsAreNeitherGoodNorBad(t *testing.T) {
	pts := []pluginsdk.SeriesPoint{
		upPt(10*time.Minute, 1), upPt(9*time.Minute, 0),
		{TS: t0.Add(-8 * time.Minute).Unix(), Min: math.NaN(), Avg: math.NaN(), Max: math.NaN()},
		{TS: t0.Add(-7 * time.Minute).Unix(), Min: math.Inf(1), Avg: 1, Max: math.Inf(1)},
		{TS: t0.Add(-6 * time.Minute).Unix(), Min: 0, Avg: 0.5, Max: 1},
		upPt(2*time.Hour, 0),
	}
	c := SLOCount(pts, t0.Add(-time.Hour).Unix())
	if c.Good != 1 || c.Bad != 2 {
		t.Fatalf("counts = %+v, want 1 good and 2 bad (mixed bucket is bad, gaps and old points skipped)", c)
	}
	if _, ok := SLOBurn(SLOCounts{}, 0.001); ok {
		t.Fatal("no data must have no burn rate")
	}
}

// stepPts returns n points 12s apart (1s offset keeps window edges unambiguous), newest first; bad(i) marks a failed run.
func stepPts(n int, bad func(i int) bool) []pluginsdk.SeriesPoint {
	pts := make([]pluginsdk.SeriesPoint, n)
	for i := range pts {
		v := 1.0
		if bad(i) {
			v = 0
		}
		pts[i] = upPt(time.Duration(i)*12*time.Second+time.Second, v)
	}
	return pts
}

func TestEvaluateBurnThresholds(t *testing.T) {
	c := Check{Name: "w", SLO: 95, SLOWindow: 24 * time.Hour}
	// Budget 5%: the 1h window holds 300 points, 5m 25, 30m 150, 6h 1800.
	older := func(i, from, count int) bool { return i >= from && i < from+count }
	cases := []struct {
		name       string
		bad        func(i int) bool
		fast, slow bool
	}{
		{"1h burn exactly 14.4 is not above", func(i int) bool { return i < 216 }, false, false},
		{"1h burn just above 14.4 fires fast", func(i int) bool { return i < 217 }, true, false},
		{"6h burn exactly 6 is not above", func(i int) bool { return i < 150 || older(i, 300, 390) }, false, false},
		{"6h burn just above 6 fires slow", func(i int) bool { return i < 150 || older(i, 300, 391) }, false, true},
		{"all good", func(int) bool { return false }, false, false},
	}
	for _, tc := range cases {
		pts := stepPts(1800, tc.bad)
		v := EvaluateSLO(c, pts, pts, t0)
		if v.Fast != tc.fast || v.Slow != tc.slow || !v.KnownFast || !v.KnownSlow {
			t.Errorf("%s: fast=%v slow=%v burn1h=%.3f burn6h=%.3f", tc.name, v.Fast, v.Slow, v.Burn1h, v.Burn6h)
		}
	}
}

func TestEvaluateNeedsBothWindowsAndData(t *testing.T) {
	c := Check{Name: "w", SLO: 99.9, SLOWindow: 24 * time.Hour}
	var old []pluginsdk.SeriesPoint
	for i := 0; i < 60; i++ {
		old = append(old, upPt(30*time.Minute+time.Duration(i)*time.Minute, 0))
	}
	if v := EvaluateSLO(c, old, old, t0); v.KnownFast || v.Fast {
		t.Errorf("a bad hour with no point in the last 5m has no fast verdict: %+v", v)
	}
	if v := EvaluateSLO(c, nil, nil, t0); v.HasBudget || v.HasBurn1h || v.KnownFast || v.KnownSlow {
		t.Errorf("empty data = %+v", v)
	}
	var rec []pluginsdk.SeriesPoint
	for i := 0; i < 60; i++ {
		v := 0.0
		if i < 6 {
			v = 1
		}
		rec = append(rec, upPt(time.Duration(i)*time.Minute, v))
	}
	if v := EvaluateSLO(c, rec, rec, t0); !v.KnownFast || v.Fast {
		t.Errorf("recovered check must leave fast burn: %+v", v)
	}
}

func TestEvaluateBudgetRemaining(t *testing.T) {
	c := Check{Name: "w", SLO: 99, SLOWindow: 24 * time.Hour}
	long := make([]pluginsdk.SeriesPoint, 1000)
	for i := range long {
		v := 1.0
		if i < 5 {
			v = 0
		}
		long[i] = upPt(time.Duration(i)*time.Minute, v)
	}
	v := EvaluateSLO(c, long, nil, t0)
	if !v.HasBudget || math.Abs(v.Remaining-50) > 1e-6 || math.Abs(v.GoodPct-99.5) > 1e-6 {
		t.Fatalf("verdict = %+v, want 50%% budget left and 99.5%% good", v)
	}
	for i := range long[:30] {
		long[i].Min, long[i].Avg, long[i].Max = 0, 0, 0
	}
	if v := EvaluateSLO(c, long, nil, t0); v.Remaining >= 0 {
		t.Fatalf("overspent budget must be negative: %+v", v)
	}
}

type sloEnv struct {
	t *testing.T
	h *pluginsdktest.FakeHost
	a *app
}

func newSLOEnv(t *testing.T, checks ...string) *sloEnv {
	t.Helper()
	h := pluginsdktest.New(t, "uptime", sloPerms, map[string]any{"checks": checks, "default_interval": "1h"})
	a := newApp(&Prober{})
	a.sched.jitter = func(time.Duration) time.Duration { return time.Hour }
	a.now = func() time.Time { return t0 }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	waitFor(t, "config applied", func() bool { cs, _ := a.store.Snapshot(); return len(cs) == len(checks) })
	return &sloEnv{t: t, h: h, a: a}
}

func (e *sloEnv) set(check string, bad bool) {
	e.h.SetSeries("plugin.uptime.check."+check+".up", stepPts(1800, func(int) bool { return bad }))
}

func alertCount(h *pluginsdktest.FakeHost, key, sev string) int {
	n := 0
	for _, a := range h.Alerts() {
		if a.Key == key && (sev == "" || a.Severity == sev) {
			n++
		}
	}
	return n
}

func resolvedCount(h *pluginsdktest.FakeHost, key string) int {
	n := 0
	for _, r := range h.Resolved() {
		if r.Key == key {
			n++
		}
	}
	return n
}

func TestSLOAlertLifecycle(t *testing.T) {
	e := newSLOEnv(t, "tcp a.test:1 name=web slo=99.9 slo_window=7d", "tcp b.test:1 name=plain")
	e.set("web", true)
	e.set("plain", true)
	e.a.evaluateSLO()
	if alertCount(e.h, "check.web.slo_fast_burn", "critical") != 1 || alertCount(e.h, "check.web.slo_slow_burn", "warning") != 1 {
		t.Fatalf("alerts = %+v", e.h.Alerts())
	}
	e.a.evaluateSLO()
	if alertCount(e.h, "check.web.slo_fast_burn", "") != 1 {
		t.Fatal("fast burn raised twice")
	}
	for _, al := range e.h.Alerts() {
		if strings.Contains(al.Key, "plain") {
			t.Fatalf("check without slo= raised %+v", al)
		}
	}
	e.set("web", false)
	e.a.evaluateSLO()
	if resolvedCount(e.h, "check.web.slo_fast_burn") != 1 || resolvedCount(e.h, "check.web.slo_slow_burn") != 1 {
		t.Fatalf("resolved = %+v", e.h.Resolved())
	}
}

func TestSLOAlertsResolveWhenSLORemovedOrCheckRemoved(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"slo removed", []string{"tcp a.test:1 name=web"}},
		{"check removed", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSLOEnv(t, "tcp a.test:1 name=web slo=99.9")
			e.set("web", true)
			e.a.evaluateSLO()
			if alertCount(e.h, "check.web.slo_fast_burn", "") != 1 {
				t.Fatalf("not raised: %+v", e.h.Alerts())
			}
			e.h.SetConfig(map[string]any{"checks": tc.lines, "default_interval": "1h"})
			waitFor(t, "slo alerts resolved", func() bool {
				return resolvedCount(e.h, "check.web.slo_fast_burn") == 1 && resolvedCount(e.h, "check.web.slo_slow_burn") == 1
			})
			e.a.evaluateSLO()
			if alertCount(e.h, "check.web.slo_fast_burn", "") != 1 {
				t.Fatal("alert raised again after removal")
			}
		})
	}
}

func TestSLORevertOnFailedCall(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", SLO: 99.9}
	fast := SLOVerdict{KnownFast: true, Fast: true, KnownSlow: true}
	ops := r.SLO(c, fast)
	if len(ops) != 1 || ops[0].Key != "check.web.slo_fast_burn" || ops[0].Severity != "critical" {
		t.Fatalf("ops = %+v", ops)
	}
	if again := r.SLO(c, fast); len(again) != 0 {
		t.Fatalf("second evaluation raised again: %+v", again)
	}
	r.Revert(ops[0])
	if again := r.SLO(c, fast); len(again) != 1 {
		t.Fatalf("after revert the raise must be retried: %+v", again)
	}
	calm := SLOVerdict{KnownFast: true, KnownSlow: true}
	res := r.SLO(c, calm)
	if len(res) != 1 || !res[0].Resolve {
		t.Fatalf("ops = %+v", res)
	}
	r.Revert(res[0])
	if again := r.SLO(c, calm); len(again) != 1 || !again[0].Resolve {
		t.Fatalf("after revert the resolve must be retried: %+v", again)
	}
}

func TestSLOUnknownVerdictKeepsAlerts(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", SLO: 99.9}
	r.SLO(c, SLOVerdict{KnownFast: true, Fast: true, KnownSlow: true, Slow: true})
	if ops := r.SLO(c, SLOVerdict{}); len(ops) != 0 {
		t.Fatalf("no data must not resolve: %+v", ops)
	}
	if ops := r.DropSLO("web"); len(ops) != 2 {
		t.Fatalf("drop must resolve both alerts: %+v", ops)
	}
}

func TestSLOPublishesBudgetOnlyForSLOChecks(t *testing.T) {
	e := newSLOEnv(t, "tcp a.test:1 name=web slo=99", "tcp b.test:1 name=plain")
	e.h.SetSeries("plugin.uptime.check.web.up", stepPts(100, func(i int) bool { return i == 0 }))
	e.a.evaluateSLO()
	got := map[string]float64{}
	for _, p := range e.h.Published() {
		for k, v := range p.Metrics {
			got[k] = v
		}
	}
	if v, ok := got["check.web.budget_remaining_pct"]; !ok || math.Abs(v) > 1e-6 {
		t.Fatalf("published = %v, want web budget 0 (1 bad of 100 against 1%%)", got)
	}
	for k := range got {
		if strings.Contains(k, "plain") {
			t.Fatalf("published %s for a check without slo=", k)
		}
	}
}

func TestSLOSeriesAllowed(t *testing.T) {
	for running, want := range map[int]int{0: 200, 90: 20, 99: 2, 100: 0, 150: 0} {
		if got := sloSeriesAllowed(running); got != want {
			t.Errorf("%d checks leave room for %d slo series, want %d", running, got, want)
		}
	}
}

func startSLOMany(t *testing.T, n int) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	lines := manyChecks(n)
	for i := range lines {
		lines[i] += " slo=99"
	}
	h := pluginsdktest.New(t, "uptime", sloPerms, map[string]any{"checks": lines, "default_interval": "1h"})
	h.SetSeriesCap(200)
	a := newApp(&Prober{})
	a.sched.jitter = func(time.Duration) time.Duration { return time.Hour }
	a.now = func() time.Time { return t0 }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	waitFor(t, "config applied", func() bool { cs, _ := a.store.Snapshot(); return len(cs) == n })
	cs, _ := a.store.Snapshot()
	for _, c := range cs {
		a.onResult(c, Result{OK: true, Latency: time.Millisecond, At: t0})
		h.SetSeries("plugin.uptime.check."+c.Name+".up", stepPts(50, func(int) bool { return false }))
	}
	a.evaluateSLO()
	return h, a
}

func publishedNames(h *pluginsdktest.FakeHost) (all map[string]bool, budget int) {
	all = map[string]bool{}
	for _, p := range h.Published() {
		for k := range p.Metrics {
			all[k] = true
			if strings.HasSuffix(k, ".budget_remaining_pct") {
				budget++
			}
		}
	}
	return all, budget
}

func TestSLOSeriesStayWithinHostCapAtMaxChecks(t *testing.T) {
	h, _ := startSLOMany(t, 100)
	names, budget := publishedNames(h)
	if len(names) != 200 || budget != 0 {
		t.Fatalf("%d series (%d budget), want 200 (0 budget)", len(names), budget)
	}
	waitFor(t, "degraded", func() bool {
		st := h.Status()
		return st.State == "degraded" && strings.Contains(st.Message, "100 objectives have no budget series")
	})
	if st := h.Status(); strings.Contains(st.Message, "not recorded") {
		t.Fatalf("checks themselves must stay recorded: %+v", st)
	}
}

func TestSLOPartialBudgetSeriesFitCap(t *testing.T) {
	h, _ := startSLOMany(t, 90)
	names, budget := publishedNames(h)
	if len(names) != 200 || budget != 20 {
		t.Fatalf("%d series (%d budget), want 200 (20 budget)", len(names), budget)
	}
	waitFor(t, "degraded", func() bool {
		return strings.Contains(h.Status().Message, "70 objectives have no budget series")
	})
}

func objectivesTable(t *testing.T, h *pluginsdktest.FakeHost) ([]string, [][]string) {
	t.Helper()
	res, err := h.Render("checks", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Widgets {
		if w.Kind == protocol.WidgetTable && w.Title == "Objectives" {
			return w.Table.Columns, w.Table.Rows
		}
	}
	return nil, nil
}

func TestObjectivesTable(t *testing.T) {
	e := newSLOEnv(t, "tcp a.test:1 name=web slo=99.9 slo_window=7d", "tcp b.test:1 name=plain")
	cols, rows := objectivesTable(t, e.h)
	if got := strings.Join(cols, ","); got != "Check,Target,Window,Good,Budget left,Burn 1h,State" || len(rows) != 1 {
		t.Fatalf("columns = %s rows = %v", got, rows)
	}
	if row := rows[0]; row[0] != "web" || row[1] != "99.9%" || row[2] != "7d" || row[6] != "waiting for first run" {
		t.Fatalf("row = %v", row)
	}
	e.h.SetSeries("plugin.uptime.check.web.up", stepPts(1800, func(i int) bool { return i < 5 }))
	e.a.evaluateSLO()
	_, rows = objectivesTable(t, e.h)
	row := rows[0]
	if row[3] != "99.722%" || row[4] != "-177.8%" || row[5] != "16.67" || row[6] != "fast burn" {
		t.Fatalf("row = %v", row)
	}
}

func TestNoObjectivesTableWithoutSLO(t *testing.T) {
	e := newSLOEnv(t, "tcp b.test:1 name=plain")
	if cols, _ := objectivesTable(t, e.h); cols != nil {
		t.Fatalf("unexpected table %v", cols)
	}
}

func TestObjectivesStates(t *testing.T) {
	c := Check{Name: "web", SLO: 99.9, SLOWindow: 24 * time.Hour}
	for _, tc := range []struct {
		st   SLOState
		want string
	}{
		{SLOState{Err: "read series: denied for a long reason", Checked: true}, "error"},
		{SLOState{}, "waiting for first run"},
		{SLOState{Checked: true}, "no data"},
		{SLOState{Checked: true, Verdict: SLOVerdict{HasBudget: true, Remaining: 40}, Slow: true}, "slow burn"},
		{SLOState{Checked: true, Verdict: SLOVerdict{HasBudget: true, Remaining: -2}}, "budget spent"},
		{SLOState{Checked: true, Verdict: SLOVerdict{HasBudget: true, Remaining: 40}}, "ok"},
	} {
		ws := Objectives([]Check{c}, map[string]SLOState{"web": tc.st})
		if got := ws[0].Table.Rows[0][6]; got != tc.want {
			t.Errorf("state = %q, want %q", got, tc.want)
		}
	}
}

func TestSLOSeriesReadErrorDegradesWithoutAlerts(t *testing.T) {
	h := pluginsdktest.New(t, "uptime", perms, map[string]any{"checks": []string{"tcp a.test:1 name=web slo=99.9"}, "default_interval": "1h"})
	a := newApp(&Prober{})
	a.sched.jitter = func(time.Duration) time.Duration { return time.Hour }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	waitFor(t, "config applied", func() bool { cs, _ := a.store.Snapshot(); return len(cs) == 1 })
	a.evaluateSLO()
	waitFor(t, "degraded", func() bool {
		st := h.Status()
		return st.State == "degraded" && strings.Contains(st.Message, "objective series read failed for web")
	})
	if len(h.Alerts()) != 0 || len(h.Resolved()) != 0 {
		t.Fatalf("alerts = %+v resolved = %+v", h.Alerts(), h.Resolved())
	}
}
