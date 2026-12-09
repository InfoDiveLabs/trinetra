package main

import (
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"math"
	"testing"
	"time"
)

var t0 = time.Unix(1_800_000_000, 0)

func pt(ago time.Duration, v float64) pluginsdk.SeriesPoint {
	return pluginsdk.SeriesPoint{TS: t0.Add(-ago).Unix(), Min: v, Avg: v, Max: v}
}

func TestBurnRateThresholdsMatchSREWorkbook(t *testing.T) {
	if FastBurn != 14.4 || FastLong != time.Hour || FastShort != 5*time.Minute {
		t.Fatalf("fast = %v over %v and %v", FastBurn, FastLong, FastShort)
	}
	if SlowBurn != 6 || SlowLong != 6*time.Hour || SlowShort != 30*time.Minute {
		t.Fatalf("slow = %v over %v and %v", SlowBurn, SlowLong, SlowShort)
	}
	const month = 30 * 24 * time.Hour
	if got := FastBurn * float64(FastLong) / float64(month); math.Abs(got-0.02) > 1e-9 {
		t.Errorf("fast burn spends %.4f of a 30d budget, want 2%%", got)
	}
	if got := SlowBurn * float64(SlowLong) / float64(month); math.Abs(got-0.05) > 1e-9 {
		t.Errorf("slow burn spends %.4f of a 30d budget, want 5%%", got)
	}
	if FastShort != FastLong/12 || SlowShort != SlowLong/12 {
		t.Errorf("short windows must be 1/12 of the long ones")
	}
}

func TestJudgeBuckets(t *testing.T) {
	cases := []struct {
		op       Op
		val      float64
		min, max float64
		want     bool
	}{
		{OpLT, 500, 10, 499, true}, {OpLT, 500, 10, 500, false},
		{OpLE, 500, 10, 500, true}, {OpLE, 500, 10, 501, false},
		{OpGT, 0, 1, 5, true}, {OpGT, 0, 0, 5, false},
		{OpGE, 1, 1, 1, true}, {OpGE, 1, 0.9, 1, false},
		{OpEQ, 1, 1, 1, true}, {OpEQ, 1, 0, 1, false},
		{OpNE, 0, 1, 1, true}, {OpNE, 0, 0, 1, false}, {OpNE, 0, -1, 1, false},
	}
	for _, c := range cases {
		if got := (Good{c.op, c.val}).Judge(c.min, c.max); got != c.want {
			t.Errorf("%v %v on [%v,%v] = %v, want %v", c.op, c.val, c.min, c.max, got, c.want)
		}
	}
}

func TestCountGapsAreNeitherGoodNorBad(t *testing.T) {
	g := Good{OpEQ, 1}
	pts := []pluginsdk.SeriesPoint{
		pt(10*time.Minute, 1), pt(9*time.Minute, 0),
		{TS: t0.Add(-8 * time.Minute).Unix(), Min: math.NaN(), Avg: math.NaN(), Max: math.NaN()},
		pt(2*time.Hour, 0),
	}
	c := Count(pts, g, t0.Add(-time.Hour).Unix())
	if c.Good != 1 || c.Bad != 1 {
		t.Fatalf("counts = %+v, want 1 good 1 bad (NaN skipped, old point outside window)", c)
	}
	if _, ok := Burn(Count(nil, g, 0), 0.001); ok {
		t.Fatal("no data must have no burn rate")
	}
}

func TestMissingIntervalDoesNotInflateBurn(t *testing.T) {
	o := Objective{Name: "web", Good: Good{OpEQ, 1}, Target: 99, Window: 24 * time.Hour}
	var pts []pluginsdk.SeriesPoint
	for m := 0; m < 20; m++ {
		pts = append(pts, pt(time.Duration(m)*time.Minute, 1))
	}
	for m := 40; m < 60; m++ {
		pts = append(pts, pt(time.Duration(m)*time.Minute, 1))
	}
	v := Evaluate(o, pts, pts, t0)
	if !v.HasBudget || v.Remaining != 100 || v.Burn1h != 0 {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestEvaluateFastBurnNeedsBothWindows(t *testing.T) {
	o := Objective{Name: "web", Good: Good{OpEQ, 1}, Target: 99.9, Window: 30 * 24 * time.Hour}
	// 1h: 60 samples, 20% bad = burn 200 > 14.4, but the last 5 minutes are all good.
	var pts []pluginsdk.SeriesPoint
	for m := 0; m < 60; m++ {
		v := 1.0
		if m >= 6 && m < 18 {
			v = 0
		}
		pts = append(pts, pt(time.Duration(m)*time.Minute, v))
	}
	v := Evaluate(o, pts, pts, t0)
	if v.Fast {
		t.Fatalf("fast fired although the 5m window recovered: %+v", v)
	}
	if !v.KnownFast {
		t.Fatal("fast must be known with data in both windows")
	}
	for m := 0; m < 5; m++ {
		pts[m].Min, pts[m].Avg, pts[m].Max = 0, 0, 0
	}
	v = Evaluate(o, pts, pts, t0)
	if !v.Fast {
		t.Fatalf("fast must fire when both windows burn above 14.4: %+v", v)
	}
}

func TestEvaluateSlowBurnAndThresholdIsStrict(t *testing.T) {
	o := Objective{Name: "web", Good: Good{OpEQ, 1}, Target: 90, Window: 30 * 24 * time.Hour}
	// budget 0.1; 60% bad over 6h would be burn 6 exactly: not above.
	var pts []pluginsdk.SeriesPoint
	for m := 0; m < 360; m++ {
		v := 1.0
		if m%10 < 6 {
			v = 0
		}
		pts = append(pts, pt(time.Duration(m)*time.Minute, v))
	}
	v := Evaluate(o, pts, pts, t0)
	if v.Slow || math.Abs(v.Burn6h-6) > 1e-9 {
		t.Fatalf("burn6h = %v slow = %v, want exactly 6 and no alert", v.Burn6h, v.Slow)
	}
	pts[359].Min, pts[359].Avg, pts[359].Max = 0, 0, 0
	pts[358].Min, pts[358].Avg, pts[358].Max = 0, 0, 0
	v = Evaluate(o, pts, pts, t0)
	if !v.Slow {
		t.Fatalf("slow must fire above 6: %+v", v)
	}
}

func TestEvaluateBudget(t *testing.T) {
	o := Objective{Name: "web", Good: Good{OpLT, 500}, Target: 99, Window: 24 * time.Hour}
	var pts []pluginsdk.SeriesPoint
	for i := 0; i < 1000; i++ {
		v := 100.0
		if i < 5 {
			v = 900
		}
		pts = append(pts, pt(time.Duration(i)*time.Minute, v))
	}
	v := Evaluate(o, pts, nil, t0)
	if !v.HasBudget || math.Abs(v.Remaining-50) > 1e-9 || math.Abs(v.GoodPct-99.5) > 1e-9 {
		t.Fatalf("verdict = %+v, want 50%% budget left at 99.5%% good", v)
	}
	if v.HasBurn1h || v.KnownFast || v.KnownSlow {
		t.Fatalf("no recent data must leave burn unknown: %+v", v)
	}
}
