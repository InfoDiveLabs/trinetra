package main

import (
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"math"
	"time"
)

// Multi-window burn-rate thresholds from the Google SRE workbook chapter "Alerting on SLOs".
// Burn rate x long window / 30 days is the share of the monthly budget spent: 14.4 x 1h = 2%, 6 x 6h = 5%.
const (
	FastBurn  = 14.4
	FastLong  = time.Hour
	FastShort = 5 * time.Minute
	SlowBurn  = 6.0
	SlowLong  = 6 * time.Hour
	SlowShort = 30 * time.Minute
)

// Counts is the number of good and bad buckets seen in a window.
type Counts struct{ Good, Bad int }

// Total is the number of judged buckets.
func (c Counts) Total() int { return c.Good + c.Bad }

// Count judges the points at or after since. NaN and infinite points are gaps, and so are intervals with no point.
// Gaps count as neither good nor bad, so a window with no data has no verdict.
func Count(pts []pluginsdk.SeriesPoint, g Good, since int64) Counts {
	var c Counts
	for _, p := range pts {
		if p.TS < since || gap(p.Min) || gap(p.Max) {
			continue
		}
		if g.Judge(p.Min, p.Max) {
			c.Good++
		} else {
			c.Bad++
		}
	}
	return c
}

func gap(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }

// Burn is the bad fraction divided by the allowed bad fraction; ok is false when there is no data.
func Burn(c Counts, budget float64) (rate float64, ok bool) {
	if c.Total() == 0 || budget <= 0 {
		return 0, false
	}
	return float64(c.Bad) / float64(c.Total()) / budget, true
}

// Remaining is the percentage of the error budget left; it goes negative when overspent.
func Remaining(c Counts, budget float64) (pct float64, ok bool) {
	r, ok := Burn(c, budget)
	if !ok {
		return 0, false
	}
	return (1 - r) * 100, true
}

// Verdict is one evaluation of an objective. A Known flag is true only when every window it needs has data.
type Verdict struct {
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

func burnOver(pts []pluginsdk.SeriesPoint, g Good, now time.Time, w time.Duration, budget float64) (float64, bool) {
	return Burn(Count(pts, g, now.Add(-w).Unix()), budget)
}

// Evaluate computes the verdict from the long-window points (budget) and the recent points (burn rates).
func Evaluate(o Objective, long, recent []pluginsdk.SeriesPoint, now time.Time) Verdict {
	var v Verdict
	budget := o.Budget()
	lc := Count(long, o.Good, now.Add(-o.Window).Unix())
	if lc.Total() > 0 {
		v.GoodPct = float64(lc.Good) / float64(lc.Total()) * 100
	}
	v.Remaining, v.HasBudget = Remaining(lc, budget)
	v.Burn1h, v.HasBurn1h = burnOver(recent, o.Good, now, FastLong, budget)
	v.Burn6h, v.HasBurn6h = burnOver(recent, o.Good, now, SlowLong, budget)
	b5, ok5 := burnOver(recent, o.Good, now, FastShort, budget)
	b30, ok30 := burnOver(recent, o.Good, now, SlowShort, budget)
	v.KnownFast = v.HasBurn1h && ok5
	v.KnownSlow = v.HasBurn6h && ok30
	v.Fast = v.KnownFast && above(v.Burn1h, FastBurn) && above(b5, FastBurn)
	v.Slow = v.KnownSlow && above(v.Burn6h, SlowBurn) && above(b30, SlowBurn)
	return v
}

func above(rate, threshold float64) bool { return rate-threshold > 1e-9 }
