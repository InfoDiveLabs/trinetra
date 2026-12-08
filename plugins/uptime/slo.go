package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

// Multiwindow burn-rate thresholds from the Google SRE workbook chapter "Alerting on SLOs":
// 14.4x over 1h spends 2% of a 30-day budget, 6x over 6h spends 5%.
const (
	FastBurn  = 14.4
	FastLong  = time.Hour
	FastShort = 5 * time.Minute
	SlowBurn  = 6.0
	SlowLong  = 6 * time.Hour
	SlowShort = 30 * time.Minute

	defaultSLOWindow = 30 * 24 * time.Hour
	minSLOWindow     = 24 * time.Hour
	maxSLOWindow     = 90 * 24 * time.Hour
	sloLongRefresh   = 10 * time.Minute
	sloEvery         = time.Minute
	resAuto          = 2
	maxSeries        = 200
)

// ParseSLODuration accepts a whole number followed by m, h, d or w (for example 30d); time.ParseDuration forms also work.
func ParseSLODuration(s string) (time.Duration, error) {
	bad := fmt.Errorf("duration %q: use a whole number and a unit such as 30d", s)
	if len(s) < 2 {
		return 0, bad
	}
	unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[s[len(s)-1]]
	if unit != 0 {
		if n, err := strconv.ParseUint(s[:len(s)-1], 10, 32); err == nil {
			return time.Duration(n) * unit, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
	}
	return 0, bad
}

// SLOCounts is the number of good and bad runs seen in a window.
type SLOCounts struct{ Good, Bad int }

// Total is the number of judged runs.
func (c SLOCounts) Total() int { return c.Good + c.Bad }

// SLOCount judges the up points at or after since: a point is good only when every run in it was up. Non-finite points are gaps and count as neither.
func SLOCount(pts []pluginsdk.SeriesPoint, since int64) SLOCounts {
	var c SLOCounts
	for _, p := range pts {
		if p.TS < since || nonFinite(p.Min) || nonFinite(p.Max) {
			continue
		}
		if p.Min == 1 && p.Max == 1 {
			c.Good++
		} else {
			c.Bad++
		}
	}
	return c
}

func nonFinite(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }

// SLOBurn is the bad fraction divided by the allowed bad fraction; ok is false when there is no data.
func SLOBurn(c SLOCounts, budget float64) (rate float64, ok bool) {
	if c.Total() == 0 || budget <= 0 {
		return 0, false
	}
	return float64(c.Bad) / float64(c.Total()) / budget, true
}

// SLOVerdict is one evaluation of a check's objective. A Known flag is true only when every window it needs has data.
type SLOVerdict struct {
	HasBudget bool
	GoodPct   float64
	Remaining float64
	HasBurn1h bool
	Burn1h    float64
	HasBurn6h bool
	Burn6h    float64
	KnownFast bool
	KnownSlow bool
	Fast      bool
	Slow      bool
}

func burnOver(pts []pluginsdk.SeriesPoint, now time.Time, w time.Duration, budget float64) (float64, bool) {
	return SLOBurn(SLOCount(pts, now.Add(-w).Unix()), budget)
}

func above(rate, threshold float64) bool { return rate-threshold > 1e-9 }

// EvaluateSLO computes the verdict from the long-window points (budget) and the recent points (burn rates).
func EvaluateSLO(c Check, long, recent []pluginsdk.SeriesPoint, now time.Time) SLOVerdict {
	var v SLOVerdict
	budget := 1 - c.SLO/100
	lc := SLOCount(long, now.Add(-c.SLOWindow).Unix())
	if lc.Total() > 0 {
		v.GoodPct = float64(lc.Good) / float64(lc.Total()) * 100
	}
	if r, ok := SLOBurn(lc, budget); ok {
		v.Remaining, v.HasBudget = (1-r)*100, true
	}
	v.Burn1h, v.HasBurn1h = burnOver(recent, now, FastLong, budget)
	v.Burn6h, v.HasBurn6h = burnOver(recent, now, SlowLong, budget)
	b5, ok5 := burnOver(recent, now, FastShort, budget)
	b30, ok30 := burnOver(recent, now, SlowShort, budget)
	v.KnownFast = v.HasBurn1h && ok5
	v.KnownSlow = v.HasBurn6h && ok30
	v.Fast = v.KnownFast && above(v.Burn1h, FastBurn) && above(b5, FastBurn)
	v.Slow = v.KnownSlow && above(v.Burn6h, SlowBurn) && above(b30, SlowBurn)
	return v
}

// sloSeriesAllowed is how many budget series fit under the host's per-plugin cap beside two series for each running check.
func sloSeriesAllowed(running int) int { return max(0, maxSeries-2*running) }

func sloFastKey(name string) string   { return "check." + name + ".slo_fast_burn" }
func sloSlowKey(name string) string   { return "check." + name + ".slo_slow_burn" }
func budgetSeries(name string) string { return "check." + name + ".budget_remaining_pct" }

func windowText(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

func remainingText(v SLOVerdict) string {
	if !v.HasBudget {
		return "unknown"
	}
	return fmt.Sprintf("%.1f%%", v.Remaining)
}

// SLO folds a verdict into the check's burn alerts. A verdict that lacks data for a window leaves that alert as it is.
func (r *Rules) SLO(c Check, v SLOVerdict) []Op {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.st[c.Name]
	if s == nil {
		s = &ruleState{}
		r.st[c.Name] = s
	}
	var ops []Op
	flip := func(known, want bool, cur *bool, key, sev, title, body string) {
		if !known || want == *cur {
			return
		}
		*cur = want
		if want {
			ops = append(ops, Op{Key: key, Severity: sev, Title: title, Body: body})
		} else {
			ops = append(ops, Op{Resolve: true, Key: key, Body: c.Name + " burn rate is back under the threshold"})
		}
	}
	flip(v.KnownFast, v.Fast, &s.sloFast, sloFastKey(c.Name), "critical",
		c.Name+" is burning its error budget fast",
		fmt.Sprintf("%.1fx over 1h and 5m (alert above %.1fx; 2%% of a 30d budget per hour). Budget left over %s: %s.", v.Burn1h, FastBurn, windowText(c.SLOWindow), remainingText(v)))
	flip(v.KnownSlow, v.Slow, &s.sloSlow, sloSlowKey(c.Name), "warning",
		c.Name+" is burning its error budget steadily",
		fmt.Sprintf("%.1fx over 6h and 30m (alert above %.1fx; 5%% of a 30d budget per 6h). Budget left over %s: %s.", v.Burn6h, SlowBurn, windowText(c.SLOWindow), remainingText(v)))
	return ops
}

// DropSLO resolves a check's burn alerts, for when its slo= is removed.
func (r *Rules) DropSLO(name string) []Op {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.st[name]; s != nil {
		return s.dropSLO(name, "slo removed")
	}
	return nil
}

func (s *ruleState) dropSLO(name, why string) []Op {
	var ops []Op
	if s.sloFast {
		s.sloFast = false
		ops = append(ops, Op{Resolve: true, Key: sloFastKey(name), Body: why})
	}
	if s.sloSlow {
		s.sloSlow = false
		ops = append(ops, Op{Resolve: true, Key: sloSlowKey(name), Body: why})
	}
	return ops
}

func (r *Rules) sloActive(name string) (fast, slow bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.st[name]; s != nil {
		return s.sloFast, s.sloSlow
	}
	return false, false
}

// SLOState is the part of a check's objective state the page and status show.
type SLOState struct {
	Verdict SLOVerdict
	Err     string
	Checked bool
	Fast    bool
	Slow    bool
}

type sloEntry struct {
	SLOState
	long   []pluginsdk.SeriesPoint
	longAt time.Time
}

// sloPlan is which objectives get a budget series and how many do not, guarded by app.mu.
type sloPlan struct {
	entries map[string]*sloEntry
	series  map[string]bool
	skipped int
}

func (a *app) fetchSLO(c Check, now time.Time, e *sloEntry) (recent, long []pluginsdk.SeriesPoint, err error) {
	metric := "plugin." + pluginID + "." + seriesNames(c)[0]
	recent, err = a.p.Series(metric, now.Add(-SlowLong).Unix(), now.Unix(), resRaw)
	if err != nil {
		return nil, nil, err
	}
	if e.long != nil && now.Sub(e.longAt) < sloLongRefresh {
		return recent, e.long, nil
	}
	long, err = a.p.Series(metric, now.Add(-c.SLOWindow).Unix(), now.Unix(), resAuto)
	if err != nil {
		return nil, nil, err
	}
	e.long, e.longAt = long, now
	return recent, long, nil
}

func (a *app) evaluateSLO() {
	a.sloMu.Lock()
	defer a.sloMu.Unlock()
	now := a.now()
	checks, _ := a.store.Snapshot()
	metrics := map[string]float64{}
	var ops []Op
	live := map[string]bool{}
	for _, c := range checks {
		if c.SLO == 0 {
			continue
		}
		live[c.Name] = true
		a.mu.Lock()
		e := a.slo.entries[c.Name]
		if e == nil {
			e = &sloEntry{}
			a.slo.entries[c.Name] = e
		}
		record := a.slo.series[c.Name]
		a.mu.Unlock()
		recent, long, err := a.fetchSLO(c, now, e)
		a.mu.Lock()
		e.Checked = true
		if err != nil {
			e.Err = err.Error()
			a.mu.Unlock()
			a.p.Logf("warn", "slo series %s: %v", c.Name, err)
			continue
		}
		e.Err = ""
		e.Verdict = EvaluateSLO(c, long, recent, now)
		v := e.Verdict
		a.mu.Unlock()
		if v.HasBudget && record {
			metrics[budgetSeries(c.Name)] = v.Remaining
		}
		ops = append(ops, a.rules.SLO(c, v)...)
		fast, slow := a.rules.sloActive(c.Name)
		a.mu.Lock()
		e.Fast, e.Slow = fast, slow
		a.mu.Unlock()
	}
	a.mu.Lock()
	for name := range a.slo.entries {
		if !live[name] {
			delete(a.slo.entries, name)
		}
	}
	a.mu.Unlock()
	if len(metrics) > 0 {
		if _, err := a.p.Publish(0, metrics); err != nil {
			a.p.Logf("warn", "publish slo: %v", err)
		}
	}
	a.send(ops)
	a.reportStatus()
}

func (a *app) sloLoop(ctx context.Context) {
	t := time.NewTicker(sloEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.sloKick:
		}
		a.evaluateSLO()
	}
}

func (a *app) sloSnapshot() map[string]SLOState {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]SLOState, len(a.slo.entries))
	for n, e := range a.slo.entries {
		out[n] = e.SLOState
	}
	return out
}

// planSLO decides which objectives get a budget series so the checks' own series and these stay under the host cap; the caller holds a.mu.
func (a *app) planSLO(checks []Check) {
	allowed := sloSeriesAllowed(len(checks))
	a.slo.series = map[string]bool{}
	a.slo.skipped = 0
	for _, c := range checks {
		if c.SLO == 0 {
			continue
		}
		if len(a.slo.series) < allowed {
			a.slo.series[c.Name] = true
		} else {
			a.slo.skipped++
		}
	}
}

func stateText(s SLOState) string {
	switch {
	case s.Err != "":
		return "error"
	case !s.Checked:
		return "waiting for first run"
	case !s.Verdict.HasBudget:
		return "no data"
	case s.Fast:
		return "fast burn"
	case s.Slow:
		return "slow burn"
	case s.Verdict.Remaining < 0:
		return "budget spent"
	}
	return "ok"
}

// Objectives renders the objectives table for the checks that set slo=; it is empty when none do.
func Objectives(checks []Check, st map[string]SLOState) []pluginsdk.Widget {
	var rows [][]string
	var errLines []string
	for _, c := range checks {
		if c.SLO == 0 {
			continue
		}
		s := st[c.Name]
		row := []string{c.Name, fmt.Sprintf("%g%%", c.SLO), windowText(c.SLOWindow), "-", "-", "-", stateText(s)}
		if v := s.Verdict; s.Err == "" {
			if v.HasBudget {
				row[3] = fmt.Sprintf("%.3f%%", v.GoodPct)
				row[4] = fmt.Sprintf("%.1f%%", v.Remaining)
			}
			if v.HasBurn1h {
				row[5] = fmt.Sprintf("%.2f", v.Burn1h)
			}
		} else {
			errLines = append(errLines, c.Name+": "+s.Err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	out := []pluginsdk.Widget{pluginsdk.Table("Objectives", []string{"Check", "Target", "Window", "Good", "Budget left", "Burn 1h", "State"}, rows)}
	if len(errLines) > 0 {
		out = append(out, pluginsdk.Text("Objective series errors", strings.Join(errLines, "\n")))
	}
	return out
}
