package main

import (
	"math"
	"sort"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const (
	beforeSec    = 30 * 60
	afterSec     = 5 * 60
	baselineSec  = 24 * 3600
	minBasePts   = 30
	minWindowPts = 3
	minAbsZ      = 3.0
	topMovers    = 8
	maxSeries    = 60
	madScale     = 1.4826
)

// Mover is one series that moved around an alert's fire time.
type Mover struct {
	Metric   string  `json:"metric"`
	Z        float64 `json:"z"`
	Baseline float64 `json:"baseline"`
	Peak     float64 `json:"peak"`
	At       int64   `json:"at"`
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// Score compares the window [fire-30m, fire+5m] against the 24h before it using the median and MAD of the baseline.
func Score(metric string, fire int64, pts []pluginsdk.SeriesPoint) (Mover, bool) {
	winFrom, winTo := fire-beforeSec, fire+afterSec
	var base, win []pluginsdk.SeriesPoint
	for _, p := range pts {
		if !finite(p.Avg) {
			continue
		}
		switch {
		case p.TS >= winFrom && p.TS <= winTo:
			win = append(win, p)
		case p.TS < winFrom && p.TS >= winFrom-baselineSec:
			base = append(base, p)
		}
	}
	if len(base) < minBasePts || len(win) < minWindowPts {
		return Mover{}, false
	}
	vals := make([]float64, len(base))
	for i, p := range base {
		vals[i] = p.Avg
	}
	med := median(vals)
	for i, p := range base {
		vals[i] = math.Abs(p.Avg - med)
	}
	scale := math.Max(madScale*median(vals), 0.01*math.Max(math.Abs(med), 1))
	best := Mover{Metric: metric, Baseline: med}
	for _, p := range win {
		z := (p.Avg - med) / scale
		if math.Abs(z) > math.Abs(best.Z) {
			best.Z, best.Peak, best.At = z, p.Avg, p.TS
		}
	}
	return best, best.Z != 0
}

// Rank returns the movers with |z| of at least minAbsZ, strongest first, at most n.
func Rank(ms []Mover, n int) []Mover {
	var out []Mover
	for _, m := range ms {
		if math.Abs(m.Z) >= minAbsZ {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := math.Abs(out[i].Z), math.Abs(out[j].Z)
		if a != b {
			return a > b
		}
		return out[i].Metric < out[j].Metric
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// SeriesNames lists the local series to examine, core series first, at most max; the second value is how many were left out.
func SeriesNames(v pluginsdk.DashboardView, containers []pluginsdk.ContainerView, max int) ([]string, int) {
	names := []string{"cpu", "mem", "swap", "load1", "load5", "load15"}
	if v.TempC > 0 {
		names = append(names, "temp")
	}
	var disks, nets, cs []string
	for _, d := range v.Disks {
		disks = append(disks, "disk:"+d.Mount)
	}
	for _, n := range v.NetIfaces {
		nets = append(nets, "net:"+n.Name+":rx", "net:"+n.Name+":tx")
	}
	for _, c := range containers {
		cs = append(cs, "docker:"+c.Name+":cpu", "docker:"+c.Name+":mem")
	}
	for _, g := range [][]string{disks, nets, cs} {
		sort.Strings(g)
		names = append(names, g...)
	}
	if len(names) > max {
		return names[:max], len(names) - max
	}
	return names, 0
}
