package trinetra

import (
	"testing"
	"time"
)

func fillRaw(t *testing.T, s SampleStore, from, to, step int64, v float64) {
	t.Helper()
	for ts := from; ts <= to; ts += step {
		if err := s.Append(ts, MetricSet{"cpu": v}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryAutoFallsBackToRawWhenRollupIsEmpty(t *testing.T) {
	s, err := OpenStore("tsfile", t.TempDir(), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_000_000)
	fillRaw(t, s, now-3*3600, now, 5, 10)

	pts, err := queryAuto(s, "cpu", now-7*86400, now, now, 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) == 0 {
		t.Fatal("auto over 7d returned no points although raw data covers the last 3h")
	}
	if len(pts) > 3*60+2 {
		t.Errorf("fallback returned %d points, want at most one per minute (~181)", len(pts))
	}
	for i := 1; i < len(pts); i++ {
		if pts[i].TS <= pts[i-1].TS {
			t.Fatalf("points not strictly ascending at %d: %d then %d", i, pts[i-1].TS, pts[i].TS)
		}
	}
}

func TestQueryAutoAppendsRawTailAfterLastRollup(t *testing.T) {
	s, err := OpenStore("tsfile", t.TempDir(), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_000_000)
	fillRaw(t, s, now-3*3600, now, 5, 10)
	if err := s.Downsample(now - 20*60); err != nil {
		t.Fatal(err)
	}

	pts, err := queryAuto(s, "cpu", now-7*86400, now, now, 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	last := pts[len(pts)-1].TS
	if last < now-60 {
		t.Errorf("newest point at now-%ds, want the raw tail included up to now", now-last)
	}
	seen := map[int64]bool{}
	for _, p := range pts {
		if seen[p.TS] {
			t.Fatalf("duplicate bucket %d across rollup and raw tail", p.TS)
		}
		seen[p.TS] = true
	}
}

func TestQueryAutoRecentRangeStaysRaw(t *testing.T) {
	s, err := OpenStore("tsfile", t.TempDir(), StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_000_000)
	fillRaw(t, s, now-600, now, 5, 10)
	pts, err := queryAuto(s, "cpu", now-600, now, now, 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 121 {
		t.Errorf("raw range returned %d points, want 121", len(pts))
	}
}
