package main

import (
	"math"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var t0 = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func hourly(hours int, at func(h int) float64) []protocol.SeriesPoint {
	var pts []protocol.SeriesPoint
	for h := -hours + 1; h <= 0; h++ {
		v := at(h)
		pts = append(pts, protocol.SeriesPoint{TS: t0.Add(time.Duration(h) * time.Hour).Unix(), Min: v, Avg: v, Max: v})
	}
	return pts
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestAnalyzeSteadyGrowth(t *testing.T) {
	pts := hourly(168, func(h int) float64 { return 60 + float64(h)/24 })
	f := analyze(pts, t0)
	if f.State != stateFilling {
		t.Fatalf("state = %v", f.State)
	}
	if !near(f.PerDay, 1, 0.01) || !near(f.Now, 60, 0.01) || !near(f.Days, 40, 0.5) {
		t.Fatalf("forecast = %+v", f)
	}
	if want := t0.Add(time.Duration(f.Days * 24 * float64(time.Hour))); !f.Full.Equal(want) {
		t.Fatalf("full = %v want %v", f.Full, want)
	}
}

func TestAnalyzeFlatAndShrinking(t *testing.T) {
	for name, at := range map[string]func(int) float64{
		"flat":      func(h int) float64 { return 70 },
		"shrinking": func(h int) float64 { return 70 - float64(h)/24 },
	} {
		f := analyze(hourly(168, at), t0)
		if f.State != stateSteady {
			t.Errorf("%s: state = %v", name, f.State)
		}
	}
}

func TestAnalyzeTooFewPoints(t *testing.T) {
	f := analyze(hourly(40, func(h int) float64 { return 50 + float64(h) }), t0)
	if f.State != stateTooFew {
		t.Fatalf("state = %v", f.State)
	}
	if f := analyze(nil, t0); f.State != stateTooFew {
		t.Fatalf("empty: state = %v", f.State)
	}
}

func TestAnalyzeToleratesGaps(t *testing.T) {
	var pts []protocol.SeriesPoint
	for _, p := range hourly(168, func(h int) float64 { return 60 + float64(h)/24 }) {
		age := t0.Unix() - p.TS
		if age > 60*3600 && age < 110*3600 {
			continue
		}
		pts = append(pts, p)
	}
	f := analyze(pts, t0)
	if f.State != stateFilling || !near(f.PerDay, 1, 0.02) {
		t.Fatalf("forecast = %+v", f)
	}
}

func TestAnalyzeStaleData(t *testing.T) {
	pts := hourly(100, func(h int) float64 { return 60 + float64(h)/24 })
	f := analyze(pts, t0.Add(10*time.Hour))
	if f.State != stateStale {
		t.Fatalf("state = %v", f.State)
	}
}

func TestAnalyzeUsesOnlyDataAfterLastBigDrop(t *testing.T) {
	pts := hourly(168, func(h int) float64 {
		if h > -72 {
			return 40 + float64(h+72)/24*0.5
		}
		return 90 + float64(h+168)/24
	})
	f := analyze(pts, t0)
	if f.State != stateFilling {
		t.Fatalf("state = %v", f.State)
	}
	if !near(f.PerDay, 0.5, 0.02) || !near(f.Now, 41.5, 0.1) {
		t.Fatalf("forecast = %+v", f)
	}
}

func TestAnalyzeCleanupLeavesTooFewPoints(t *testing.T) {
	pts := hourly(168, func(h int) float64 {
		if h > -10 {
			return 30
		}
		return 95 + float64(h)/48
	})
	if f := analyze(pts, t0); f.State != stateTooFew {
		t.Fatalf("state = %v", f.State)
	}
}

func TestAnalyzeRobustToOutliers(t *testing.T) {
	pts := hourly(168, func(h int) float64 { return 60 + float64(h)/24 })
	pts[20].Avg += 3
	pts[90].Avg -= 4
	pts[150].Avg += 6
	f := analyze(pts, t0)
	if f.State != stateFilling || !near(f.PerDay, 1, 0.05) {
		t.Fatalf("forecast = %+v", f)
	}
}

func TestAnalyzeAlreadyFull(t *testing.T) {
	f := analyze(hourly(100, func(h int) float64 { return 100 + float64(h)/48 }), t0)
	if f.State != stateFilling || f.Days != 0 {
		t.Fatalf("forecast = %+v", f)
	}
}

func TestAnalyzeGarbage(t *testing.T) {
	pts := []protocol.SeriesPoint{
		{TS: 0, Avg: math.NaN()}, {TS: -5, Avg: 3}, {TS: t0.Unix() + 99999, Avg: 50},
		{TS: t0.Unix(), Avg: math.Inf(1)}, {TS: t0.Unix(), Avg: 1e308}, {TS: t0.Unix() - 3600, Avg: -4},
	}
	_ = analyze(pts, t0)
	rev := hourly(100, func(h int) float64 { return 60 + float64(h)/24 })
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	if f := analyze(rev, t0); f.State != stateFilling {
		t.Fatalf("unsorted input: state = %v", f.State)
	}
}

func TestSlugs(t *testing.T) {
	got := slugs([]string{"/", "/var/lib", "/var_lib", "/Data Disk", "/mnt/ü"})
	want := map[string]string{"/": "root", "/var/lib": "var_lib", "/var_lib": "var_lib_2", "/Data Disk": "data_disk", "/mnt/ü": "mnt"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("slug(%q) = %q want %q", k, got[k], v)
		}
	}
}
