package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()

func ev(key, kind string, at int64) pluginsdk.AlertRecord {
	return pluginsdk.AlertRecord{Key: key, Kind: kind, Time: at, Source: "anomaly", Title: key}
}

func cycles(key string, starts []int64, length int64) []pluginsdk.AlertRecord {
	var out []pluginsdk.AlertRecord
	for _, s := range starts {
		out = append(out, ev(key, "fire", s), ev(key, "recover", s+length))
	}
	return out
}

func find(t *testing.T, stats []Stat, key string) Stat {
	t.Helper()
	for _, s := range stats {
		if s.Key == key {
			return s
		}
	}
	t.Fatalf("no stat for %q in %+v", key, stats)
	return Stat{}
}

func joined(s Stat) string { return strings.Join(s.Suggestions, " | ") }

func TestFlappingNeedsFourCyclesInAnHour(t *testing.T) {
	flap := cycles("flap", []int64{t0, t0 + 600, t0 + 1200, t0 + 1800}, 60)
	spread := cycles("spread", []int64{t0, t0 + 4000, t0 + 8000, t0 + 12000}, 60)
	three := cycles("three", []int64{t0, t0 + 600, t0 + 1200}, 60)
	stats := Analyze(append(append(flap, spread...), three...), time.UTC)
	if !find(t, stats, "flap").Flapping {
		t.Error("4 cycles in 30 minutes should flap")
	}
	if find(t, stats, "spread").Flapping || find(t, stats, "three").Flapping {
		t.Error("spread-out or only 3 cycles must not flap")
	}
}

func TestFlappingWindowIsSlidingAndCountsRecovery(t *testing.T) {
	late := cycles("late", []int64{t0, t0 + 1000, t0 + 2000, t0 + 3500}, 300)
	if find(t, Analyze(late, time.UTC), "late").Flapping {
		t.Error("last recovery lands after 1h from the first fire")
	}
	mixed := cycles("m", []int64{t0, t0 + 9000, t0 + 20000, t0 + 20500, t0 + 21000, t0 + 21500}, 30)
	if !find(t, Analyze(mixed, time.UTC), "m").Flapping {
		t.Error("4 cycles later in the history should be found by sliding")
	}
}

func TestSlowRecoveryMedianAndFastShare(t *testing.T) {
	var recs []pluginsdk.AlertRecord
	for i, l := range []int64{3600, 7200, 10800, 14400} {
		recs = append(recs, cycles("slow", []int64{t0 + int64(i)*86400}, l)...)
	}
	s := find(t, Analyze(recs, time.UTC), "slow")
	if s.Fires != 4 || s.Cycles != 4 || s.MedianTTR != 9000 || s.FastShare != 0 || s.Flapping {
		t.Fatalf("stat = %+v", s)
	}
	for _, sg := range s.Suggestions {
		if strings.Contains(sg, "recovered within 2 minutes") {
			t.Errorf("slow alert got for-duration advice: %q", sg)
		}
	}
}

func TestFastRecoverShareAndMedianEvenCount(t *testing.T) {
	recs := append(cycles("a", []int64{t0, t0 + 10000}, 60), cycles("a", []int64{t0 + 20000, t0 + 30000}, 600)...)
	s := find(t, Analyze(recs, time.UTC), "a")
	if s.FastShare != 0.5 || s.MedianTTR != 330 {
		t.Fatalf("stat = %+v", s)
	}
}

func TestOpenAlertsAndOrphanRecovers(t *testing.T) {
	recs := []pluginsdk.AlertRecord{
		ev("orphan", "recover", t0),
		ev("open", "fire", t0), ev("open", "recover", t0+30), ev("open", "fire", t0+5000),
		ev("dup", "fire", t0), ev("dup", "fire", t0+10), ev("dup", "recover", t0+50),
	}
	stats := Analyze(recs, time.UTC)
	for _, s := range stats {
		if s.Key == "orphan" {
			t.Fatalf("recover without a fire produced a row: %+v", s)
		}
	}
	o := find(t, stats, "open")
	if o.Fires != 2 || o.Open != 1 || o.Cycles != 1 || o.MedianTTR != 30 {
		t.Fatalf("open = %+v", o)
	}
	d := find(t, stats, "dup")
	if d.Fires != 1 || d.Cycles != 1 || d.MedianTTR != 50 {
		t.Fatalf("dup = %+v", d)
	}
}

func TestOnlyOpenFireHasNoRecoveryNumbers(t *testing.T) {
	s := find(t, Analyze([]pluginsdk.AlertRecord{ev("x", "fire", t0)}, time.UTC), "x")
	if s.Fires != 1 || s.Open != 1 || s.Cycles != 0 || s.FastShare != 0 || s.MedianTTR != 0 {
		t.Fatalf("stat = %+v", s)
	}
}

func TestReportKindsAndGarbageIgnored(t *testing.T) {
	recs := []pluginsdk.AlertRecord{
		{Key: "digest", Kind: "report", Time: t0},
		{Key: "", Kind: "fire", Time: t0},
		{Key: "k", Kind: "weird", Time: t0},
		{Key: "k", Kind: "", Time: t0},
		{Key: "k", Kind: "recover", Time: -5},
	}
	if got := Analyze(recs, time.UTC); len(got) != 0 {
		t.Fatalf("stats = %+v", got)
	}
	if got := Analyze(nil, time.UTC); len(got) != 0 {
		t.Fatalf("nil input stats = %+v", got)
	}
}

func TestRecoverBeforeFireByClockSkewDoesNotGoNegative(t *testing.T) {
	recs := []pluginsdk.AlertRecord{ev("k", "fire", t0+10), ev("k", "recover", t0+10)}
	if s := find(t, Analyze(recs, time.UTC), "k"); s.MedianTTR != 0 || s.Cycles != 1 {
		t.Fatalf("stat = %+v", s)
	}
}

func fireAtHours(key string, hours []int, days int) []pluginsdk.AlertRecord {
	var out []pluginsdk.AlertRecord
	for d := 0; d < days; d++ {
		for _, h := range hours {
			out = append(out, cycles(key, []int64{t0 + int64(d)*86400 + int64(h)*3600 + 120}, 900)...)
		}
	}
	return out
}

func TestSilenceWindowClustered(t *testing.T) {
	recs := fireAtHours("nightly", []int{2}, 6)
	recs = append(recs, fireAtHours("nightly", []int{14}, 1)...)
	s := find(t, Analyze(recs, time.UTC), "nightly")
	if !strings.Contains(joined(s), "Silence it during 02:00–03:00 (local time of this host): 6 of 7 fires") {
		t.Fatalf("suggestions = %q", joined(s))
	}
}

func TestSilenceWindowWrapsMidnight(t *testing.T) {
	recs := fireAtHours("wrap", []int{23, 0, 1}, 3)
	s := find(t, Analyze(recs, time.UTC), "wrap")
	if !strings.Contains(joined(s), "Silence it during 23:00–02:00") {
		t.Fatalf("suggestions = %q", joined(s))
	}
}

func TestSilenceWindowRespectsLocalZone(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	recs := fireAtHours("tz", []int{20}, 6)
	s := find(t, Analyze(recs, ist), "tz")
	if !strings.Contains(joined(s), "01:00–02:00") {
		t.Fatalf("suggestions = %q", joined(s))
	}
}

func TestNoSilenceWhenSpreadOrTooFew(t *testing.T) {
	spread := fireAtHours("spread", []int{1, 5, 9, 13, 17, 21}, 2)
	few := fireAtHours("few", []int{2}, 4)
	over := fireAtHours("over", []int{0, 2, 4, 6}, 3)
	stats := Analyze(append(append(spread, few...), over...), time.UTC)
	for _, k := range []string{"spread", "few", "over"} {
		if strings.Contains(joined(find(t, stats, k)), "Silence") {
			t.Errorf("%s got a silence suggestion: %q", k, joined(find(t, stats, k)))
		}
	}
}

func TestSilenceThresholdIsSeventyPercent(t *testing.T) {
	ten := append(fireAtHours("seven", []int{3}, 7), fireAtHours("seven", []int{12}, 3)...)
	six := append(fireAtHours("six", []int{3}, 6), fireAtHours("six", []int{12}, 4)...)
	stats := Analyze(append(ten, six...), time.UTC)
	if !strings.Contains(joined(find(t, stats, "seven")), "Silence") {
		t.Error("7 of 10 should qualify")
	}
	if strings.Contains(joined(find(t, stats, "six")), "Silence") {
		t.Error("6 of 10 should not qualify")
	}
}

func valued(key string, vals []float64, thr float64) []pluginsdk.AlertRecord {
	var out []pluginsdk.AlertRecord
	for i, v := range vals {
		at := t0 + int64(i)*5000
		f := ev(key, "fire", at)
		f.Title = fmt.Sprintf("%s = %.1f ≥ threshold %.1f", key, v, thr)
		out = append(out, f, ev(key, "recover", at+600))
	}
	return out
}

func TestRaiseThresholdParsesCoreText(t *testing.T) {
	vals := []float64{90.2, 91.0, 90.5, 93.4, 90.1, 92.0, 90.8, 91.7, 90.3, 94.6}
	s := find(t, Analyze(valued("mem", vals, 90), time.UTC), "mem")
	want := "Raise the threshold from 90 to about 95 (set thresholds.mem_pct): 95% of its fires read 95 or less when they fired."
	if !strings.Contains(joined(s), want) {
		t.Fatalf("suggestions = %q", joined(s))
	}
}

func TestRaiseThresholdDiskAndCulpritSuffix(t *testing.T) {
	recs := valued("disk:/var", []float64{91, 91, 91, 91}, 90)
	for i := range recs {
		if recs[i].Kind == "fire" {
			recs[i].Title += " (top: postgres 40%)"
		}
	}
	for i := 0; i < 4; i++ {
		recs[i*2+1].Time = recs[i*2].Time + 30
	}
	got := joined(find(t, Analyze(recs, time.UTC), "disk:/var"))
	if !strings.Contains(got, "from 90 to about 91 (set thresholds.disk_pct)") {
		t.Fatalf("suggestions = %q", got)
	}
}

func TestRaiseThresholdAlwaysAboveCurrent(t *testing.T) {
	recs := valued("cpu", []float64{95, 95, 95, 95, 95, 95, 95, 95, 95, 95}, 95)
	got := joined(find(t, Analyze(recs, time.UTC), "cpu"))
	if !strings.Contains(got, "from 95 to about 96 (set thresholds.cpu_pct)") {
		t.Fatalf("suggestions = %q", got)
	}
}

func TestRaiseThresholdGenericWhenTextUnparsable(t *testing.T) {
	var recs []pluginsdk.AlertRecord
	for i := 0; i < 5; i++ {
		at := t0 + int64(i)*5000
		f := ev("svc", "fire", at)
		f.Title = "svc is 91.0 is 3.2σ from baseline"
		recs = append(recs, f, ev("svc", "recover", at+60))
	}
	got := joined(find(t, Analyze(recs, time.UTC), "svc"))
	if !strings.Contains(got, "Raise this alert's threshold so short spikes stop firing it.") || strings.Contains(got, "about") {
		t.Fatalf("suggestions = %q", got)
	}
}

func TestQuietAlertGetsNoSuggestion(t *testing.T) {
	s := find(t, Analyze(cycles("calm", []int64{t0, t0 + 86400}, 3000), time.UTC), "calm")
	if len(s.Suggestions) != 0 {
		t.Fatalf("suggestions = %q", joined(s))
	}
}

func TestForDurationWordingPerKind(t *testing.T) {
	starts := []int64{t0, t0 + 5000, t0 + 10000, t0 + 15000, t0 + 20000}
	var recs []pluginsdk.AlertRecord
	for _, k := range []string{"fleet:rule:hot-web", "plugin.uptime.check.api.down", "plugin.other.thing", "cpu"} {
		recs = append(recs, cycles(k, starts, 45)...)
	}
	stats := Analyze(recs, time.UTC)
	cases := map[string]string{
		"fleet:rule:hot-web":           "Add a `for 5m` clause to the end of that fleet rule's expression",
		"plugin.uptime.check.api.down": `Raise "Down after failed runs" (down_after_runs) in the uptime plugin settings.`,
		"plugin.other.thing":           "setting of the plugin that raises it",
		"cpu":                          "Built-in alerts have no for-duration setting",
	}
	for k, want := range cases {
		got := joined(find(t, stats, k))
		if !strings.Contains(got, "100% of its fires recovered within 2 minutes.") || !strings.Contains(got, want) {
			t.Errorf("%s suggestions = %q, want %q", k, got, want)
		}
	}
}

func TestForDurationNeedsMostFast(t *testing.T) {
	recs := append(cycles("m", []int64{t0, t0 + 5000}, 60), cycles("m", []int64{t0 + 10000, t0 + 15000, t0 + 20000}, 3000)...)
	if strings.Contains(joined(find(t, Analyze(recs, time.UTC), "m")), "recovered within 2 minutes") {
		t.Fatal("2 of 5 recovering fast got for-duration advice")
	}
}

func TestSortedByFiresThenKey(t *testing.T) {
	recs := append(cycles("b", []int64{t0, t0 + 9000}, 3000), cycles("a", []int64{t0, t0 + 9000}, 3000)...)
	recs = append(recs, cycles("z", []int64{t0, t0 + 9000, t0 + 18000}, 3000)...)
	stats := Analyze(recs, time.UTC)
	var keys []string
	for _, s := range stats {
		keys = append(keys, s.Key)
	}
	if strings.Join(keys, ",") != "z,a,b" {
		t.Fatalf("order = %v", keys)
	}
}

func hostLike(events []pluginsdk.AlertRecord, calls *int) func(from, to int64, limit int) ([]pluginsdk.AlertRecord, error) {
	all := append([]pluginsdk.AlertRecord(nil), events...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Time > all[j].Time })
	return func(from, to int64, limit int) ([]pluginsdk.AlertRecord, error) {
		*calls++
		var out []pluginsdk.AlertRecord
		for _, e := range all {
			if e.Time >= from && (to <= 0 || e.Time <= to) && len(out) < limit {
				out = append(out, e)
			}
		}
		return out, nil
	}
}

func TestFetchHistoryPagesBackwardsWithoutLossOrDuplicates(t *testing.T) {
	var all []pluginsdk.AlertRecord
	for i := 0; i < 2500; i++ {
		all = append(all, ev(fmt.Sprintf("k%d", i%7), "fire", t0+int64(i)*10))
	}
	calls := 0
	got, oldest, trunc, err := fetchHistory(hostLike(all, &calls), t0, t0+30000)
	if err != nil || trunc || len(got) != 2500 || calls != 3 || oldest != t0 {
		t.Fatalf("len=%d calls=%d oldest=%d trunc=%v err=%v", len(got), calls, oldest, trunc, err)
	}
}

func TestFetchHistorySharedTimestampAtPageBoundary(t *testing.T) {
	var all []pluginsdk.AlertRecord
	for i := 0; i < 1500; i++ {
		all = append(all, ev(fmt.Sprintf("k%d", i), "fire", t0+int64(i/3)))
	}
	calls := 0
	got, _, trunc, err := fetchHistory(hostLike(all, &calls), t0, t0+2000)
	if err != nil || trunc || len(got) != 1500 {
		t.Fatalf("len=%d trunc=%v err=%v", len(got), trunc, err)
	}
}

func TestFetchHistoryExactlyOnePageStops(t *testing.T) {
	var all []pluginsdk.AlertRecord
	for i := 0; i < pageSize; i++ {
		all = append(all, ev("k", "fire", t0+int64(i)))
	}
	calls := 0
	got, _, trunc, _ := fetchHistory(hostLike(all, &calls), t0-5000, t0+5000)
	if len(got) != pageSize || trunc || calls != 2 {
		t.Fatalf("len=%d calls=%d trunc=%v", len(got), calls, trunc)
	}
}

func TestFetchHistoryOneSecondFloodStillTerminates(t *testing.T) {
	var all []pluginsdk.AlertRecord
	for i := 0; i < 2500; i++ {
		all = append(all, ev(fmt.Sprintf("k%d", i), "fire", t0+100))
	}
	calls := 0
	_, _, trunc, err := fetchHistory(hostLike(all, &calls), t0, t0+200)
	if err != nil || calls > maxPages {
		t.Fatalf("calls=%d trunc=%v err=%v", calls, trunc, err)
	}
}

func TestFetchHistoryStopsAtPageCap(t *testing.T) {
	calls := 0
	endless := func(from, to int64, limit int) ([]pluginsdk.AlertRecord, error) {
		calls++
		out := make([]pluginsdk.AlertRecord, limit)
		for i := range out {
			out[i] = ev(fmt.Sprintf("k%d", i), "fire", to-int64(i))
		}
		return out, nil
	}
	got, oldest, trunc, err := fetchHistory(endless, 0, 10_000_000)
	if err != nil || !trunc || calls != maxPages || len(got) != maxPages*pageSize || oldest <= 0 {
		t.Fatalf("calls=%d len=%d oldest=%d trunc=%v err=%v", calls, len(got), oldest, trunc, err)
	}
}

func TestFetchHistoryError(t *testing.T) {
	boom := func(from, to int64, limit int) ([]pluginsdk.AlertRecord, error) { return nil, errors.New("denied") }
	if _, _, _, err := fetchHistory(boom, 0, 10); err == nil {
		t.Fatal("error not returned")
	}
}

func TestFetchHistoryEmpty(t *testing.T) {
	calls := 0
	got, _, trunc, err := fetchHistory(hostLike(nil, &calls), 0, 10)
	if err != nil || trunc || len(got) != 0 || calls != 1 {
		t.Fatalf("got=%v calls=%d trunc=%v err=%v", got, calls, trunc, err)
	}
}
