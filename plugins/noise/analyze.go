package main

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const (
	flapCycles     = 4
	flapWindowSec  = 3600
	fastRecoverSec = 120
	minNoisyFires  = 4
	manyFires      = 10
	minClusterFire = 5
	maxClusterHrs  = 3
	clusterShare   = 0.7
	forShare       = 0.6
	pageSize       = 1000
	maxPages       = 20
)

var valueRE = regexp.MustCompile(`^\s*\S+ = (-?[0-9]+(?:\.[0-9]+)?)\s*≥\s*threshold (-?[0-9]+(?:\.[0-9]+)?)`)

// Stat is one alert key's behaviour over the analysed window.
type Stat struct {
	Key         string
	Source      string
	Fires       int
	Open        int
	Cycles      int
	Flapping    bool
	MedianTTR   int64
	FastShare   float64
	Suggestions []string
}

type cycle struct{ fire, recover int64 }

type keyData struct {
	source string
	cycles []cycle
	fires  []int64
	open   int64
	isOpen bool
	values []float64
	thr    float64
}

// Analyze pairs fire and recover records per key and derives the noise metrics and suggestions; loc decides which local hour a fire belongs to.
func Analyze(recs []pluginsdk.AlertRecord, loc *time.Location) []Stat {
	sorted := append([]pluginsdk.AlertRecord(nil), recs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Time < sorted[j].Time })
	data := map[string]*keyData{}
	for _, r := range sorted {
		if r.Key == "" || (r.Kind != "fire" && r.Kind != "recover") {
			continue
		}
		d := data[r.Key]
		if d == nil {
			d = &keyData{}
			data[r.Key] = d
		}
		if r.Source != "" {
			d.source = r.Source
		}
		switch r.Kind {
		case "fire":
			if d.isOpen {
				continue
			}
			d.isOpen, d.open = true, r.Time
			d.fires = append(d.fires, r.Time)
			if m := valueRE.FindStringSubmatch(r.Title); m != nil {
				v, e1 := strconv.ParseFloat(m[1], 64)
				t, e2 := strconv.ParseFloat(m[2], 64)
				if e1 == nil && e2 == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
					d.values = append(d.values, v)
					d.thr = t
				}
			}
		case "recover":
			if !d.isOpen {
				continue
			}
			d.isOpen = false
			d.cycles = append(d.cycles, cycle{fire: d.open, recover: r.Time})
		}
	}
	var out []Stat
	for key, d := range data {
		if len(d.fires) > 0 {
			out = append(out, d.stat(key, loc))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Fires != out[j].Fires {
			return out[i].Fires > out[j].Fires
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (d *keyData) stat(key string, loc *time.Location) Stat {
	s := Stat{Key: key, Source: d.source, Fires: len(d.fires), Cycles: len(d.cycles), Flapping: flapping(d.cycles)}
	if d.isOpen {
		s.Open = 1
	}
	if n := len(d.cycles); n > 0 {
		ttr := make([]int64, n)
		fast := 0
		for i, c := range d.cycles {
			ttr[i] = max(c.recover-c.fire, 0)
			if ttr[i] <= fastRecoverSec {
				fast++
			}
		}
		sort.Slice(ttr, func(i, j int) bool { return ttr[i] < ttr[j] })
		if n%2 == 1 {
			s.MedianTTR = ttr[n/2]
		} else {
			s.MedianTTR = (ttr[n/2-1] + ttr[n/2]) / 2
		}
		s.FastShare = float64(fast) / float64(n)
	}
	s.Suggestions = d.suggest(key, s, loc)
	return s
}

func flapping(cs []cycle) bool {
	for i := 0; i+flapCycles-1 < len(cs); i++ {
		if cs[i+flapCycles-1].recover-cs[i].fire <= flapWindowSec {
			return true
		}
	}
	return false
}

func (d *keyData) suggest(key string, s Stat, loc *time.Location) []string {
	var out []string
	if s.Fires >= minNoisyFires && (s.Flapping || s.Fires >= manyFires || (s.Cycles > 0 && s.FastShare >= 0.5)) {
		out = append(out, d.raiseSentence(key))
	}
	if s.Cycles >= minNoisyFires && s.FastShare >= forShare {
		out = append(out, forSentence(key, s))
	}
	if w, n, ok := cluster(d.fires, loc); ok {
		out = append(out, fmt.Sprintf("Silence it during %02d:00–%02d:00 (local time of this host): %d of %d fires fell in that window.", w.start, (w.start+w.hours)%24, n, s.Fires))
	}
	return out
}

func configKey(key string) string {
	switch {
	case key == "cpu":
		return "thresholds.cpu_pct"
	case key == "mem":
		return "thresholds.mem_pct"
	case key == "swap":
		return "thresholds.swap_pct"
	case key == "temp":
		return "thresholds.temp_c"
	case strings.HasPrefix(key, "disk:"):
		return "thresholds.disk_pct"
	}
	return ""
}

func (d *keyData) raiseSentence(key string) string {
	if len(d.values)*2 >= len(d.fires) && len(d.values) > 0 {
		vs := append([]float64(nil), d.values...)
		sort.Float64s(vs)
		to := math.Ceil(vs[int(math.Ceil(0.95*float64(len(vs))))-1])
		if to <= d.thr {
			to = d.thr + 1
		}
		where := ""
		if ck := configKey(key); ck != "" {
			where = " (set " + ck + ")"
		}
		return fmt.Sprintf("Raise the threshold from %s to about %s%s: 95%% of its fires read %s or less when they fired.", num(d.thr), num(to), where, num(to))
	}
	return "Raise this alert's threshold so short spikes stop firing it."
}

func forSentence(key string, s Stat) string {
	lead := fmt.Sprintf("%.0f%% of its fires recovered within 2 minutes.", s.FastShare*100)
	switch {
	case strings.HasPrefix(key, "fleet:rule:"):
		return lead + " Add a `for 5m` clause to the end of that fleet rule's expression so it must hold for 5 minutes before it fires (the minimum is 1m)."
	case strings.HasPrefix(key, "plugin.uptime.check.") && strings.HasSuffix(key, ".down"):
		return lead + " Raise \"Down after failed runs\" (down_after_runs) in the uptime plugin settings."
	case strings.HasPrefix(key, "plugin."):
		return lead + " Raise the hold or consecutive-failure setting of the plugin that raises it, if it has one."
	}
	return lead + " Built-in alerts have no for-duration setting; raise the threshold, or move the check into a fleet rule with a `for` clause."
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

type window struct{ start, hours int }

// cluster finds the shortest run of at most 3 local hours (wrapping past midnight) holding at least 70% of the fires.
func cluster(fires []int64, loc *time.Location) (window, int, bool) {
	if len(fires) < minClusterFire {
		return window{}, 0, false
	}
	var hist [24]int
	for _, f := range fires {
		hist[time.Unix(f, 0).In(loc).Hour()]++
	}
	need := int(math.Ceil(clusterShare * float64(len(fires))))
	for width := 1; width <= maxClusterHrs; width++ {
		best, bestStart := 0, 0
		for st := 0; st < 24; st++ {
			n := 0
			for k := 0; k < width; k++ {
				n += hist[(st+k)%24]
			}
			if n > best {
				best, bestStart = n, st
			}
		}
		if best >= need {
			return window{bestStart, width}, best, true
		}
	}
	return window{}, 0, false
}

// fetchHistory pages backwards through [from, to] by moving To to the oldest time seen and dropping duplicates at page boundaries; truncated reports that the page cap stopped it before reaching from, and oldest is how far back it got.
func fetchHistory(get func(from, to int64, limit int) ([]pluginsdk.AlertRecord, error), from, to int64) (recs []pluginsdk.AlertRecord, oldest int64, truncated bool, err error) {
	seen := map[string]bool{}
	oldest = to
	for page := 0; page < maxPages; page++ {
		got, gerr := get(from, to, pageSize)
		if gerr != nil {
			return recs, oldest, false, gerr
		}
		pageOldest := int64(math.MaxInt64)
		for _, r := range got {
			pageOldest = min(pageOldest, r.Time)
			id := fmt.Sprintf("%s|%s|%d|%s|%s", r.Key, r.Kind, r.Time, r.Source, r.Title)
			if !seen[id] {
				seen[id] = true
				recs = append(recs, r)
			}
		}
		if len(got) < pageSize || pageOldest <= from {
			return recs, from, false, nil
		}
		oldest = pageOldest
		if pageOldest >= to {
			to = pageOldest - 1
		} else {
			to = pageOldest
		}
	}
	return recs, oldest, true, nil
}
