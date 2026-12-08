package main

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const fire = int64(1_800_000_000)

func series(seed int64, level, noise float64, spikeAt int64, spike float64) []pluginsdk.SeriesPoint {
	r := rand.New(rand.NewSource(seed))
	var pts []pluginsdk.SeriesPoint
	for ts := fire - baselineSec - beforeSec; ts <= fire+afterSec; ts += 60 {
		v := level + (r.Float64()-0.5)*noise
		if spike != 0 && ts >= spikeAt && ts <= spikeAt+180 {
			v += spike
		}
		pts = append(pts, pluginsdk.SeriesPoint{TS: ts, Min: v, Avg: v, Max: v})
	}
	return pts
}

func TestScoreFindsSpike(t *testing.T) {
	m, ok := Score("cpu", fire, series(1, 20, 4, fire-120, 60))
	if !ok || m.Z < 10 || m.Peak < 70 || m.Baseline < 18 || m.Baseline > 22 {
		t.Fatalf("spike = %+v ok=%v", m, ok)
	}
	m, ok = Score("mem", fire, series(2, 50, 4, fire-900, -40))
	if !ok || m.Z > -10 {
		t.Fatalf("drop = %+v ok=%v", m, ok)
	}
}

func TestScoreQuietSeriesIsBelowThreshold(t *testing.T) {
	m, ok := Score("load1", fire, series(3, 1, 0.2, 0, 0))
	if ok && math.Abs(m.Z) >= minAbsZ {
		t.Fatalf("noise scored %+v", m)
	}
}

func TestScoreIsRobustToBaselineOutliers(t *testing.T) {
	pts := series(4, 10, 2, 0, 0)
	for i := 100; i < 130; i++ {
		pts[i].Avg = 1000
	}
	m, ok := Score("x", fire, pts)
	if ok && math.Abs(m.Z) >= minAbsZ {
		t.Fatalf("baseline outliers leaked into the score: %+v", m)
	}
}

func TestScoreFlatBaseline(t *testing.T) {
	m, ok := Score("flat", fire, series(5, 0, 0, fire-60, 1))
	if !ok || m.Z < minAbsZ || math.IsInf(m.Z, 0) || math.IsNaN(m.Z) {
		t.Fatalf("flat = %+v ok=%v", m, ok)
	}
}

func TestScoreDegenerateInput(t *testing.T) {
	nan := series(6, 5, 1, fire-60, 20)
	nan[10].Avg = math.NaN()
	nan[11].Avg = math.Inf(1)
	if m, ok := Score("nan", fire, nan); !ok || math.IsNaN(m.Z) || math.IsInf(m.Z, 0) {
		t.Fatalf("nan = %+v ok=%v", m, ok)
	}
	for name, pts := range map[string][]pluginsdk.SeriesPoint{
		"nil":        nil,
		"empty":      {},
		"few base":   series(7, 5, 1, 0, 0)[baselineSec/60+20:],
		"only base":  series(8, 5, 1, 0, 0)[:100],
		"zero ts":    {{}, {}, {}},
		"one window": {{TS: fire}},
	} {
		if m, ok := Score(name, fire, pts); ok {
			t.Errorf("%s scored %+v", name, m)
		}
	}
}

func TestRankOrdersAndCaps(t *testing.T) {
	var ms []Mover
	for i := 0; i < 12; i++ {
		ms = append(ms, Mover{Metric: fmt.Sprintf("m%02d", i), Z: float64(i + 1)})
	}
	ms = append(ms, Mover{Metric: "neg", Z: -20}, Mover{Metric: "quiet", Z: 2.9})
	got := Rank(ms, topMovers)
	if len(got) != topMovers || got[0].Metric != "neg" || got[1].Metric != "m11" {
		t.Fatalf("rank = %+v", got)
	}
	for _, m := range got {
		if m.Metric == "quiet" {
			t.Fatal("below-threshold mover ranked")
		}
	}
	if Rank(nil, 8) != nil {
		t.Fatal("empty rank not nil")
	}
}

func TestSeriesNamesBoundedAndOrdered(t *testing.T) {
	v := pluginsdk.DashboardView{TempC: 40,
		Disks:     []pluginsdk.DiskView{{Mount: "/"}, {Mount: "/data"}},
		NetIfaces: []pluginsdk.NetIfaceView{{Name: "eth0"}}}
	cs := []pluginsdk.ContainerView{{Name: "web"}}
	got, left := SeriesNames(v, cs, maxSeries)
	want := []string{"cpu", "mem", "swap", "load1", "load5", "load15", "temp", "disk:/", "disk:/data", "net:eth0:rx", "net:eth0:tx", "docker:web:cpu", "docker:web:mem"}
	if left != 0 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("names = %v left %d", got, left)
	}
	var many []pluginsdk.ContainerView
	for i := 0; i < 100; i++ {
		many = append(many, pluginsdk.ContainerView{Name: fmt.Sprintf("c%03d", i)})
	}
	got, left = SeriesNames(v, many, maxSeries)
	if len(got) != maxSeries || left != 11+200-maxSeries || got[0] != "cpu" {
		t.Fatalf("len %d left %d", len(got), left)
	}
}
