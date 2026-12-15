// Package trinetra: samplestore.go defines the SampleStore abstraction described in
// docs/handbook/09-storage-and-data-model.md.
package trinetra

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// MetricSet maps a metric id (e.g. "cpu", "mem", "disk:/") to its current
// value at a single point in time.
type MetricSet map[string]float64

// Point is one time-series sample.
type Point struct {
	TS  int64
	Min float64
	Avg float64
	Max float64
}

// Resolution names a query granularity.
type Resolution string

const (
	ResRaw Resolution = "raw"
	Res1m  Resolution = "1m"
)

// SampleStore is the storage seam every caller (daemon, handlers, digests)
// depends on instead of a concrete file format. See docs/handbook/09-storage-and-data-model.md.
type SampleStore interface {
	// Append records one timestamped sample of one or more metrics.
	Append(ts int64, m MetricSet) error
	// Query returns the points for metric within [from, to] at the given
	// resolution, ordered by TS ascending.
	Query(metric string, from, to int64, res Resolution) ([]Point, error)
	// AppendEvent records a downtime event.
	AppendEvent(e DownEvent) error
	// Events returns downtime events overlapping [from, to].
	Events(from, to int64) ([]DownEvent, error)
	// PurgeEvents rewrites the downtime-event log keeping only events for which keep returns
	// true, reporting how many were removed.
	PurgeEvents(keep func(DownEvent) bool) (int, error)
	// Prune applies the backend's retention policy relative to nowUnix.
	Prune(nowUnix int64) error
	// Downsample rolls completed raw buckets into the 1m resolution, relative to nowUnix (a
	// bucket is "completed" once its end has passed).
	Downsample(nowUnix int64) error
	// Close releases any resources held by the backend.
	Close() error
	// Stats reports the storage engine's cardinality/disk cost: seriesCount is the number of
	// distinct time series the backend is tracking.
	Stats() (seriesCount int, diskBytes int64, err error)
}

// StoreOptions configures a SampleStore's per-resolution retention policy
// (docs/handbook/09-storage-and-data-model.md "Resolutions, downsampling & retention").
type StoreOptions struct {
	RawRetention    time.Duration
	RollupRetention time.Duration
	EventRetention  time.Duration
}

// defaultRawRetention/defaultRollupRetention/defaultEventRetention match the
// defaults documented in docs/handbook/09-storage-and-data-model.md and config.Default().
const (
	defaultRawRetention    = 48 * time.Hour
	defaultRollupRetention = 720 * time.Hour // 30d
	defaultEventRetention  = 720 * time.Hour // 30d
)

// withDefaults returns opts with any zero/negative field replaced by the package defaults.
func (o StoreOptions) withDefaults() StoreOptions {
	if o.RawRetention <= 0 {
		o.RawRetention = defaultRawRetention
	}
	if o.RollupRetention <= 0 {
		o.RollupRetention = defaultRollupRetention
	}
	if o.EventRetention <= 0 {
		o.EventRetention = defaultEventRetention
	}
	return o
}

// PickResolution returns the coarsest resolution that still satisfies a query over [from,
// to]: ResRaw when the range's start falls within the high-resolution window.
func PickResolution(from, to int64, nowUnix int64, rawRetention time.Duration) Resolution {
	cutoff := nowUnix - int64(rawRetention.Seconds())
	if from >= cutoff {
		return ResRaw
	}
	return Res1m
}

// queryAuto answers a ResAuto query: PickResolution's tier, but when that is the 1m rollup it
// also covers whatever the rollup does not hold yet (a fresh host, or the raw tail since the
// last Downsample) from raw data, bucketed to 1m so the point count stays bounded by the
// raw retention in minutes.
func queryAuto(store SampleStore, metric string, from, to, nowUnix int64, rawRetention time.Duration) ([]Point, error) {
	res := PickResolution(from, to, nowUnix, rawRetention)
	if res == ResRaw {
		return store.Query(metric, from, to, ResRaw)
	}
	pts, err := store.Query(metric, from, to, Res1m)
	if err != nil {
		return nil, err
	}
	tailFrom := from
	if n := len(pts); n > 0 {
		tailFrom = pts[n-1].TS + tsRollupBucketSeconds
	}
	if tailFrom > to {
		return pts, nil
	}
	if cut := nowUnix - int64(rawRetention.Seconds()); tailFrom < cut {
		tailFrom = cut
	}
	raw, err := store.Query(metric, tailFrom, to, ResRaw)
	if err != nil {
		return nil, err
	}
	return append(pts, bucketTo1m(raw)...), nil
}

// bucketTo1m folds raw points into 1m min/avg/max buckets, ascending by bucket start.
func bucketTo1m(raw []Point) []Point {
	var out []Point
	var sum float64
	var count int64
	for _, p := range raw {
		key := (p.TS / tsRollupBucketSeconds) * tsRollupBucketSeconds
		if n := len(out); n > 0 && out[n-1].TS == key {
			b := &out[n-1]
			if p.Min < b.Min {
				b.Min = p.Min
			}
			if p.Max > b.Max {
				b.Max = p.Max
			}
			sum += p.Avg
			count++
			b.Avg = sum / float64(count)
			continue
		}
		out = append(out, Point{TS: key, Min: p.Min, Avg: p.Avg, Max: p.Max})
		sum, count = p.Avg, 1
	}
	return out
}

// OpenStore constructs a SampleStore for the named backend rooted at dir, applying opts
// (retention policy) to it.
func OpenStore(backend, dir string, opts StoreOptions) (SampleStore, error) {
	switch backend {
	case "memory":
		return newMemStore(opts), nil
	case "tsfile":
		return newTSFileStore(dir, opts)
	default:
		return nil, fmt.Errorf("storage backend %q not implemented yet", backend)
	}
}

// memStore is an in-memory reference implementation of SampleStore.
type memStore struct {
	mu     sync.Mutex
	series map[string][]Point
	events []DownEvent
	opts   StoreOptions
}

func newMemStore(opts StoreOptions) *memStore {
	return &memStore{series: make(map[string][]Point), opts: opts.withDefaults()}
}

func (m *memStore) Append(ts int64, ms MetricSet) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for metric, v := range ms {
		m.series[metric] = append(m.series[metric], Point{TS: ts, Min: v, Avg: v, Max: v})
	}
	return nil
}

// Query returns points for metric within [from, to], inclusive, ordered by
// TS ascending. res is accepted but ignored (see memStore doc comment).
func (m *memStore) Query(metric string, from, to int64, res Resolution) ([]Point, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pts := m.series[metric]
	out := make([]Point, 0, len(pts))
	for _, p := range pts {
		if p.TS >= from && p.TS <= to {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out, nil
}

func (m *memStore) AppendEvent(e DownEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
	return nil
}

func (m *memStore) PurgeEvents(keep func(DownEvent) bool) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.events[:0]
	removed := 0
	for _, e := range m.events {
		if keep(e) {
			kept = append(kept, e)
		} else {
			removed++
		}
	}
	m.events = kept
	return removed, nil
}

// Events returns downtime events overlapping [from, to] -- i.e. End>=from &&
// Start<=to -- mirroring the existing Store.DownSince semantics (End>=since).
func (m *memStore) Events(from, to int64) ([]DownEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]DownEvent, 0, len(m.events))
	for _, e := range m.events {
		if e.End >= from && e.Start <= to {
			out = append(out, e)
		}
	}
	return out, nil
}

// Prune drops points older than nowUnix - RollupRetention.
func (m *memStore) Prune(nowUnix int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := nowUnix - int64(m.opts.RollupRetention.Seconds())
	for metric, pts := range m.series {
		kept := pts[:0:0]
		for _, p := range pts {
			if p.TS >= cut {
				kept = append(kept, p)
			}
		}
		m.series[metric] = kept
	}
	eventCut := nowUnix - int64(m.opts.EventRetention.Seconds())
	kept := m.events[:0:0]
	for _, e := range m.events {
		if e.End >= eventCut {
			kept = append(kept, e)
		}
	}
	m.events = kept
	return nil
}

// Downsample is a no-op for memStore: it keeps only raw data and serves any resolution from
// that same series (see the type doc comment), so there is nothing to roll up.
func (m *memStore) Downsample(nowUnix int64) error { return nil }

func (m *memStore) Close() error { return nil }

// Stats reports the number of in-memory metric series and always 0 diskBytes (memStore is
// non-persistent; see the SampleStore.Stats doc comment).
func (m *memStore) Stats() (int, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.series), 0, nil
}
