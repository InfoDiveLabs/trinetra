// Package trinetra: alertlog.go implements the alert event log -- an append-only JSONL
// history of every alert notification the daemon has dispatched.
package trinetra

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// Delivery records the outcome of dispatching one AlertEvent to one channel.
type Delivery struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Err     string `json:"err,omitempty"`
}

// AlertEvent is one line in the alert log: a record that an Alert was
// dispatched, plus which channels it was actually delivered to.
type AlertEvent struct {
	Time      int64      `json:"time"`
	Key       string     `json:"key"`
	Title     string     `json:"title"`
	Severity  string     `json:"severity"`
	Kind      string     `json:"kind"` // "fire" | "recover"
	Source    string     `json:"source"`
	Delivered []Delivery `json:"delivered,omitempty"`

	// RoutedToMaster is true when a child held a valid lease for this alert at enqueue time,
	// so it was NOT enqueued for local delivery.
	RoutedToMaster bool `json:"routed_to_master,omitempty"`
	// DeliveredLocally is true on the second AlertEvent a child's handoff records when a
	// routed alert's receipt never arrived.
	DeliveredLocally bool `json:"delivered_locally,omitempty"`
	// FiredAt is the original fire (or recover) event's unix time.
	FiredAt int64 `json:"fired_at,omitempty"`
}

// AlertLog is a thin wrapper around a single JSONL file holding AlertEvents.
type AlertLog struct {
	path string
	mu   sync.Mutex
	tee  atomic.Pointer[func(AlertEvent)]
}

// NewAlertLog returns an AlertLog backed by path.
func NewAlertLog(path string) *AlertLog { return &AlertLog{path: path} }

// SetTee installs f to receive every event after it is appended (the fleet
// child ships alert history to the master). nil clears it.
func (l *AlertLog) SetTee(f func(AlertEvent)) {
	if f == nil {
		l.tee.Store(nil)
		return
	}
	l.tee.Store(&f)
}

// AppendAlertEvent appends ev to the log.
func (l *AlertLog) AppendAlertEvent(ev AlertEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := appendJSONL(l.path, ev); err != nil {
		return err
	}
	if f := l.tee.Load(); f != nil {
		(*f)(ev)
	}
	return nil
}

// deliveryRecord is one line of the delivery sidecar: the outcome of one attempt to
// deliver the event identified by (Key, Kind, Time) to one channel.
type deliveryRecord struct {
	Time    int64  `json:"time"`
	Key     string `json:"key"`
	Kind    string `json:"kind"`
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Err     string `json:"err,omitempty"`
}

type eventID struct {
	key, kind string
	time      int64
}

func (l *AlertLog) deliveriesPath() string {
	return strings.TrimSuffix(l.path, ".jsonl") + "-deliveries.jsonl"
}

// scanJSONL decodes each well-formed line of path into a T and passes it to fn; malformed
// lines are skipped and a missing file is not an error.
func scanJSONL[T any](path string, fn func(T)) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var v T
		if json.Unmarshal([]byte(line), &v) != nil {
			continue
		}
		fn(v)
	}
	return sc.Err()
}

func (l *AlertLog) rawEventsSince(sinceUnix int64) ([]AlertEvent, error) {
	var out []AlertEvent
	err := scanJSONL(l.path, func(ev AlertEvent) {
		if ev.Time >= sinceUnix {
			out = append(out, ev)
		}
	})
	return out, err
}

// AlertEventsSince returns every AlertEvent with Time >= sinceUnix, in on-disk
// (chronological append) order, with delivery outcomes from the sidecar merged into
// Delivered (the last result per channel wins).
func (l *AlertLog) AlertEventsSince(sinceUnix int64) ([]AlertEvent, error) {
	results := map[eventID][]Delivery{}
	if err := scanJSONL(l.deliveriesPath(), func(r deliveryRecord) {
		if r.Time < sinceUnix {
			return
		}
		id := eventID{r.Key, r.Kind, r.Time}
		results[id] = mergeDelivery(results[id], Delivery{Channel: r.Channel, OK: r.OK, Err: r.Err})
	}); err != nil {
		return nil, err
	}
	out, err := l.rawEventsSince(sinceUnix)
	if err != nil || len(results) == 0 {
		return out, err
	}
	last := map[eventID]int{}
	for i, e := range out {
		if !e.RoutedToMaster {
			last[eventID{e.Key, e.Kind, e.Time}] = i
		}
	}
	for id, ds := range results {
		i, ok := last[id]
		if !ok {
			continue
		}
		cur := append([]Delivery(nil), out[i].Delivered...)
		for _, d := range ds {
			cur = mergeDelivery(cur, d)
		}
		out[i].Delivered = cur
	}
	return out, nil
}

func mergeDelivery(cur []Delivery, d Delivery) []Delivery {
	for i := range cur {
		if cur[i].Channel == d.Channel {
			cur[i] = d
			return cur
		}
	}
	return append(cur, d)
}

// PruneAlertLog rewrites the log and the delivery sidecar keeping only entries with
// Time >= beforeUnix, dropping everything older.
func (l *AlertLog) PruneAlertLog(beforeUnix int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := os.Stat(l.path); os.IsNotExist(err) {
		return nil // nothing to prune; don't create an empty file
	}
	if err := pruneJSONL(l.path, beforeUnix, func(e AlertEvent) int64 { return e.Time }); err != nil {
		return err
	}
	if _, err := os.Stat(l.deliveriesPath()); os.IsNotExist(err) {
		return nil
	}
	return pruneJSONL(l.deliveriesPath(), beforeUnix, func(r deliveryRecord) int64 { return r.Time })
}

// pruneJSONL rewrites path without the items older than beforeUnix, and leaves the file alone when there are none.
func pruneJSONL[T any](path string, beforeUnix int64, timeOf func(T) int64) error {
	var keep []T
	dropped := false
	if err := scanJSONL(path, func(it T) {
		if timeOf(it) >= beforeUnix {
			keep = append(keep, it)
		} else {
			dropped = true
		}
	}); err != nil {
		return err
	}
	if !dropped {
		return nil
	}
	return rewriteJSONL(path, keep)
}

func rewriteJSONL[T any](path string, items []T) error {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	for _, it := range items {
		if err := enc.Encode(it); err != nil {
			return err
		}
	}
	return writeFileAtomic(path, []byte(buf.String()), 0o644)
}

// deliveriesFrom converts the Dispatcher's []DeliveryResult into the []Delivery shape
// persisted in the alert log: OK is true iff Err was nil.
func deliveriesFrom(results []DeliveryResult) []Delivery {
	if len(results) == 0 {
		return nil
	}
	out := make([]Delivery, len(results))
	for i, r := range results {
		d := Delivery{Channel: r.Channel, OK: r.Err == nil}
		if r.Err != nil {
			d.Err = r.Err.Error()
		}
		out[i] = d
	}
	return out
}

// RecordDeliveries appends one sidecar line per delivery outcome for the event identified
// by key, kind and t; the alert log itself is never rewritten.
func (l *AlertLog) RecordDeliveries(key, kind string, t int64, ds []Delivery) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range ds {
		if err := appendJSONL(l.deliveriesPath(), deliveryRecord{Time: t, Key: key, Kind: kind, Channel: d.Channel, OK: d.OK, Err: d.Err}); err != nil {
			return err
		}
	}
	return nil
}

// attachDeliveryLog records every delivery attempt q makes into l.
func attachDeliveryLog(q *NotifierQueue, l *AlertLog) {
	q.SetObserver(func(a Alert, results []DeliveryResult) {
		_ = l.RecordDeliveries(a.Key, a.Kind, a.Time, deliveriesFrom(results))
	})
}
