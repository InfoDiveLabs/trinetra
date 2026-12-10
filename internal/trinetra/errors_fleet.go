package trinetra

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
)

const (
	shipEvery       = 60 * time.Second
	shipMaxRecords  = 200
	shipMaxBytes    = 128 << 10
	shipRecordBytes = 8 << 10
	shipStackBytes  = 4 << 10

	ingestMaxRecords = 200
	ingestPerMinute  = 200
	ingestBurst      = 2000
	ingestMaxAhead   = 5 * time.Minute
	ingestMaxVersion = 64
	ingestMaxCount   = 1_000_000
	ingestMaxIDs     = 4096
	ingestWarnEvery  = time.Minute

	errorsOutboxBytes = 4 << 20
)

var (
	childComponentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,63}$`)
	childErrIDRE     = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

var childErrorShipper atomic.Pointer[errorShipper]

func setChildErrorShipper(s *errorShipper) { childErrorShipper.Store(s) }

func fleetErrorsOnWrite(r errlog.Record) {
	if s := childErrorShipper.Load(); s != nil {
		s.add(r)
	}
}

type errorShipper struct {
	host    string
	send    func(ts int64, d fleet.ErrorsData)
	now     func() time.Time
	mu      sync.Mutex
	buf     []json.RawMessage
	dropped int
}

func newErrorShipper(host string, send func(ts int64, d fleet.ErrorsData), now func() time.Time) *errorShipper {
	return &errorShipper{host: host, send: send, now: now}
}

func (s *errorShipper) add(r errlog.Record) {
	if r.Host != s.host {
		return
	}
	b := wireRecord(r)
	if b == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) >= shipMaxRecords {
		s.buf = append(s.buf[:0:0], s.buf[1:]...)
		s.dropped = min(s.dropped+1, ingestMaxCount)
	}
	s.buf = append(s.buf, b)
}

func (s *errorShipper) ship() {
	s.mu.Lock()
	if len(s.buf) == 0 {
		s.mu.Unlock()
		return
	}
	size, n := 64, 0
	for n < len(s.buf) && n < shipMaxRecords && size+len(s.buf[n])+1 <= shipMaxBytes {
		size += len(s.buf[n]) + 1
		n++
	}
	d := fleet.ErrorsData{Records: s.buf[:n:n], Dropped: s.dropped}
	s.buf = append([]json.RawMessage(nil), s.buf[n:]...)
	s.dropped = 0
	s.mu.Unlock()
	s.send(s.now().Unix(), d)
}

func (s *errorShipper) run(ctx context.Context) {
	t := time.NewTicker(shipEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.ship()
		}
	}
}

func wireRecord(r errlog.Record) json.RawMessage {
	r = errlog.Clean(r)
	r.Msg = errlog.RedactSecrets(r.Msg)
	r.Stack = cutUTF8(errlog.RedactSecrets(r.Stack), shipStackBytes)
	r.Fields = wireFields(r.Fields)
	b, err := json.Marshal(r)
	for err == nil && len(b) > shipRecordBytes && len(r.Fields) > 0 {
		big := ""
		for k, v := range r.Fields {
			if len(v) > len(r.Fields[big]) || big == "" {
				big = k
			}
		}
		delete(r.Fields, big)
		b, err = json.Marshal(r)
	}
	if err != nil || len(b) > shipRecordBytes {
		return nil
	}
	return b
}

func wireFields(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		switch {
		case offWireKey(k):
		case errlog.SecretKey(k) || errlog.RedactSecrets(k) != k:
			out[k] = "[redacted]"
		default:
			out[k] = errlog.RedactSecrets(v)
		}
	}
	return out
}

func offWireKey(k string) bool {
	l := strings.ToLower(k)
	return strings.Contains(strings.ReplaceAll(l, "detail", ""), "tail") || strings.Contains(l, "argv")
}

func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type nodeNamer interface {
	Get(id string) (fleet.Node, bool)
}

type nodeLimiter struct {
	self  string
	mu    sync.Mutex
	nodes map[string]*nodeBudget
}

type nodeBudget struct {
	mu      sync.Mutex
	tokens  float64
	at      time.Time
	last    map[string]time.Time
	refused int
	warned  time.Time
}

func newNodeLimiter(self string) *nodeLimiter {
	return &nodeLimiter{self: self, nodes: map[string]*nodeBudget{}}
}

func (l *nodeLimiter) budget(nodeID string, now time.Time) *nodeBudget {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.nodes[nodeID]
	if b == nil {
		b = &nodeBudget{tokens: ingestBurst, at: now, last: map[string]time.Time{}}
		l.nodes[nodeID] = b
	}
	return b
}

func (b *nodeBudget) refill(now time.Time) {
	if dt := now.Sub(b.at); dt > 0 {
		b.tokens = min(ingestBurst, b.tokens+dt.Minutes()*ingestPerMinute)
		b.at = now
	}
}

func (b *nodeBudget) remember(id string, t time.Time) {
	if _, ok := b.last[id]; !ok && len(b.last) >= ingestMaxIDs {
		oldest, first := "", true
		for k, v := range b.last {
			if first || v.Before(b.last[oldest]) {
				oldest, first = k, false
			}
		}
		delete(b.last, oldest)
	}
	b.last[id] = t
}

func ingestChildErrors(j *errlog.Journal, reg nodeNamer, limit *nodeLimiter, nodeID string, d fleet.ErrorsData, now time.Time) {
	host := nodeID
	if n, ok := reg.Get(nodeID); ok && n.Name != "" && !strings.EqualFold(n.Name, limit.self) && n.Name == errlog.Clean(errlog.Record{Host: n.Name}).Host {
		host = n.Name
	}
	b := limit.budget(nodeID, now)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	recs := d.Records
	if len(recs) > ingestMaxRecords {
		b.refused = min(b.refused+len(recs)-ingestMaxRecords, ingestMaxCount)
		recs = recs[:ingestMaxRecords]
	}
	if d.Dropped > 0 {
		b.refused = min(b.refused+min(d.Dropped, ingestMaxCount), ingestMaxCount)
	}
	for _, raw := range recs {
		if b.tokens < 1 || j.Busy() {
			b.refused = min(b.refused+1, ingestMaxCount)
			continue
		}
		var r errlog.Record
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		r, t := sanitizeChildRecord(r, host, nodeID, now)
		if last, ok := b.last[r.ErrID]; ok && !t.After(last) {
			continue
		}
		b.tokens--
		b.remember(r.ErrID, t)
		j.Write(r)
	}
	if b.refused > 0 && now.Sub(b.warned) >= ingestWarnEvery {
		j.Write(errlog.Record{Level: errlog.LevelWarn, Component: "fleet", Msg: fmt.Sprintf("fleet: %d error records from %s dropped", b.refused, host)})
		b.refused, b.warned = 0, now
	}
}

func sanitizeChildRecord(r errlog.Record, host, nodeID string, now time.Time) (errlog.Record, time.Time) {
	r = errlog.Clean(r)
	r.Host = host
	if !childComponentRE.MatchString(r.Component) {
		r.Component = "unknown"
	}
	r.Msg = errlog.RedactSecrets(r.Msg)
	r.Stack = errlog.RedactSecrets(r.Stack)
	childID := r.ErrID
	if !childErrIDRE.MatchString(childID) {
		childID = ""
	}
	r.ErrID = nodeErrID(nodeID, r.Component, childID, r.Msg)
	t, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil || t.After(now.Add(ingestMaxAhead)) {
		t = now
	}
	r.Time = t.UTC().Format(time.RFC3339Nano)
	r.Count = max(1, min(r.Count, ingestMaxCount))
	r.Version = cutUTF8(r.Version, ingestMaxVersion)
	fields := wireFields(r.Fields)
	delete(fields, "node_id")
	if len(fields) >= errlog.MaxFields {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys[errlog.MaxFields-1:] {
			delete(fields, k)
		}
	}
	if fields == nil {
		fields = map[string]string{}
	}
	fields["node_id"] = nodeID
	r.Fields = fields
	return errlog.Clean(r), t
}

func nodeErrID(nodeID, component, childID, msg string) string {
	if childID != "" {
		return errlog.ErrID(nodeID+"\x00"+component, childID, "")
	}
	return errlog.ErrID(nodeID+"\x00"+component, errlog.Template(msg), "")
}
