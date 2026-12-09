package main

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const (
	minPoints    = 48
	maxPoints    = 400
	stepDrop     = 5.0
	staleAfter   = 6 * time.Hour
	steadyPerDay = 0.01
	horizonDays  = 3650
	critDays     = 3.0
	window       = 7 * 24 * time.Hour
)

// State says what the analysis of one series concluded.
type State int

const (
	stateFilling State = iota
	stateSteady
	stateTooFew
	stateStale
)

// Forecast is the capacity trend of one series.
type Forecast struct {
	State  State
	Now    float64
	PerDay float64
	Days   float64
	Full   time.Time
	Points int
}

type bucket struct {
	x float64
	v float64
}

func bucketize(pts []pluginsdk.SeriesPoint, now time.Time) []bucket {
	sums := map[int64]float64{}
	counts := map[int64]int{}
	for _, p := range pts {
		if p.TS <= 0 || p.TS > now.Unix() || math.IsNaN(p.Avg) || math.IsInf(p.Avg, 0) || p.Avg < 0 || p.Avg > 1000 {
			continue
		}
		h := p.TS / 3600
		sums[h] += p.Avg
		counts[h]++
	}
	keys := make([]int64, 0, len(sums))
	for h := range sums {
		keys = append(keys, h)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	if len(keys) > maxPoints {
		keys = keys[len(keys)-maxPoints:]
	}
	out := make([]bucket, len(keys))
	for i, h := range keys {
		out[i] = bucket{x: float64(h) / 24, v: sums[h] / float64(counts[h])}
	}
	return out
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func medianOf(bs []bucket) float64 {
	v := make([]float64, len(bs))
	for i, b := range bs {
		v[i] = b.v
	}
	return median(v)
}

// afterLastDrop returns the buckets after the last level drop of stepDrop or more, so a cleanup does not skew the trend.
func afterLastDrop(bs []bucket) []bucket {
	start := 0
	for i := 1; i < len(bs); i++ {
		lo := i - 3
		if lo < 0 {
			lo = 0
		}
		hi := i + 3
		if hi > len(bs) {
			hi = len(bs)
		}
		if medianOf(bs[lo:i])-medianOf(bs[i:hi]) >= stepDrop {
			start = i
		}
	}
	return bs[start:]
}

func theilSen(bs []bucket) float64 {
	slopes := make([]float64, 0, len(bs)*(len(bs)-1)/2)
	for i := 0; i < len(bs); i++ {
		for j := i + 1; j < len(bs); j++ {
			if dx := bs[j].x - bs[i].x; dx > 0 {
				slopes = append(slopes, (bs[j].v-bs[i].v)/dx)
			}
		}
	}
	if len(slopes) == 0 {
		return 0
	}
	return median(slopes)
}

// analyze fits a Theil-Sen trend to pts (percent used) and projects when the series reaches 100.
func analyze(pts []pluginsdk.SeriesPoint, now time.Time) Forecast {
	bs := bucketize(pts, now)
	if len(bs) == 0 {
		return Forecast{State: stateTooFew}
	}
	last := bs[len(bs)-1]
	f := Forecast{Now: last.v}
	if now.Sub(time.Unix(int64(last.x*24*3600), 0)) > staleAfter {
		f.State = stateStale
		return f
	}
	bs = afterLastDrop(bs)
	f.Points = len(bs)
	if len(bs) < minPoints {
		f.State = stateTooFew
		return f
	}
	f.PerDay = theilSen(bs)
	if f.PerDay <= steadyPerDay {
		f.State = stateSteady
		return f
	}
	f.Days = math.Max(0, (100-f.Now)/f.PerDay)
	if f.Days > horizonDays {
		f.State = stateSteady
		return f
	}
	f.State = stateFilling
	f.Full = now.Add(time.Duration(f.Days * 24 * float64(time.Hour)))
	return f
}

// slugs maps each name to a metric-safe, unique slug.
func slugs(names []string) map[string]string {
	out := make(map[string]string, len(names))
	used := map[string]bool{}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	for _, n := range sorted {
		base := slug(n)
		s := base
		for i := 2; used[s]; i++ {
			s = base + "_" + strconv.Itoa(i)
		}
		used[s] = true
		out[n] = s
	}
	return out
}

func slug(name string) string {
	if name == "/" {
		return "root"
	}
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	if s == "" {
		return "disk"
	}
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}
