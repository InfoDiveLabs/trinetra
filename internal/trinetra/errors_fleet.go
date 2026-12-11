package trinetra

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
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

	ingestBytesPerMinute = 256 << 10
	ingestBytesBurst     = 1 << 20
	fleetBytesPerMinute  = 512 << 10
	fleetBytesBurst      = 2 << 20
	ingestMaxAge         = 7 * 24 * time.Hour
	ingestMaxComponents  = 64

	errorsOutboxBytes   = 4 << 20
	errorsOutboxSegment = 256 << 10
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
	b, _ := fitRecord(r)
	return b
}

// fitRecord drops the largest fields not in keep, then halves the stack and the message, until r encodes in shipRecordBytes.
func fitRecord(r errlog.Record, keep ...string) (json.RawMessage, errlog.Record) {
	r.Fields = maps.Clone(r.Fields)
	for {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, r
		}
		over := len(b) - shipRecordBytes
		if over <= 0 {
			return b, r
		}
		if big := largestField(r.Fields, keep); big != "" {
			for over > 0 && big != "" {
				over -= jsonLen(big) + jsonLen(r.Fields[big]) + 2
				delete(r.Fields, big)
				big = largestField(r.Fields, keep)
			}
			continue
		}
		switch {
		case r.Stack != "":
			r.Stack = cutUTF8(r.Stack, len(r.Stack)/2)
		case r.Msg != "":
			r.Msg = cutUTF8(r.Msg, len(r.Msg)/2)
		default:
			return nil, r
		}
	}
}

func jsonLen(s string) int {
	b, _ := json.Marshal(s)
	return len(b)
}

func largestField(f map[string]string, keep []string) string {
	big := ""
	for k, v := range f {
		if slices.Contains(keep, k) {
			continue
		}
		if big == "" || len(k)+len(v) > len(big)+len(f[big]) || len(k)+len(v) == len(big)+len(f[big]) && k > big {
			big = k
		}
	}
	return big
}

var wireKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func wireFields(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		switch {
		case offWireKey(k) || !wireKeyRE.MatchString(k) || errlog.RedactSecrets(k) != k:
		case errlog.SecretKey(k):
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
	self    string
	mu      sync.Mutex
	nodes   map[string]*nodeBudget
	bytes   float64
	bytesAt time.Time
}

type nodeBudget struct {
	mu       sync.Mutex
	tokens   float64
	bytes    float64
	at       time.Time
	last     map[string]time.Time
	comps    map[string]bool
	refused  int
	reported int
	warned   time.Time
}

func newNodeLimiter(self string) *nodeLimiter {
	return &nodeLimiter{self: self, nodes: map[string]*nodeBudget{}, bytes: fleetBytesBurst}
}

// reserve takes n bytes from the fleet-wide budget, or reports that it cannot.
func (l *nodeLimiter) reserve(n int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bytesAt.IsZero() {
		l.bytesAt = now
	}
	if dt := now.Sub(l.bytesAt); dt > 0 {
		l.bytes = min(fleetBytesBurst, l.bytes+dt.Minutes()*fleetBytesPerMinute)
		l.bytesAt = now
	}
	if l.bytes < float64(n) {
		return false
	}
	l.bytes -= float64(n)
	return true
}

func (l *nodeLimiter) refund(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bytes = min(fleetBytesBurst, l.bytes+float64(n))
}

func (l *nodeLimiter) budget(nodeID string, now time.Time) *nodeBudget {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.nodes[nodeID]
	if b == nil {
		b = &nodeBudget{tokens: ingestBurst, bytes: ingestBytesBurst, at: now, last: map[string]time.Time{}, comps: map[string]bool{}}
		l.nodes[nodeID] = b
	}
	return b
}

func (b *nodeBudget) refill(now time.Time) {
	if dt := now.Sub(b.at); dt > 0 {
		b.tokens = min(ingestBurst, b.tokens+dt.Minutes()*ingestPerMinute)
		b.bytes = min(ingestBytesBurst, b.bytes+dt.Minutes()*ingestBytesPerMinute)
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

func (b *nodeBudget) resent(nodeID string, r errlog.Record) bool {
	if !childErrIDRE.MatchString(r.ErrID) || !childComponentRE.MatchString(r.Component) || !b.comps[r.Component] {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, r.Time)
	last, seen := b.last[nodeErrID(nodeID, r.Component, r.ErrID, "")]
	return err == nil && seen && !t.After(last)
}

func (b *nodeBudget) component(c string) string {
	if b.comps[c] {
		return c
	}
	if len(b.comps) >= ingestMaxComponents {
		return "unknown"
	}
	b.comps[c] = true
	return c
}

type childItem struct {
	r    errlog.Record
	key  time.Time
	size int
}

// ingestChildErrors stores a child's records under its node; fleet.ErrBusy means nothing was stored and the batch should be retried.
func ingestChildErrors(j *errlog.Journal, reg nodeNamer, limit *nodeLimiter, nodeID string, d fleet.ErrorsData, now time.Time) error {
	host := nodeID
	if n, ok := reg.Get(nodeID); ok && n.Name != "" && !strings.EqualFold(n.Name, limit.self) && n.Name == errlog.Clean(errlog.Record{Host: n.Name}).Host {
		host = n.Name
	}
	b := limit.budget(nodeID, now)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	recs, refused := d.Records, 0
	if len(recs) > ingestMaxRecords {
		refused, recs = len(recs)-ingestMaxRecords, recs[:ingestMaxRecords]
	}
	var items []childItem
	size := 0
	for i, raw := range recs {
		var r errlog.Record
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		if b.resent(nodeID, r) {
			continue
		}
		it, ok := sanitizeChildRecord(r, host, nodeID, now, b.component)
		if !ok {
			refused++
			continue
		}
		if last, seen := b.last[it.r.ErrID]; seen && !it.key.IsZero() && !it.key.After(last) {
			continue
		}
		if size+it.size > shipMaxBytes {
			refused += len(recs) - i
			break
		}
		size += it.size
		items = append(items, it)
	}
	if len(items) > 0 && (j.Busy() || b.bytes < float64(size) || !limit.reserve(size, now)) {
		return fleet.ErrBusy
	}
	unused := size
	if len(items) > 0 || len(recs) == 0 {
		b.refused = min(b.refused+refused, ingestMaxCount)
		b.reported = min(b.reported+max(0, min(d.Dropped, ingestMaxCount)), ingestMaxCount)
	}
	for _, it := range items {
		if b.tokens < 1 {
			b.refused = min(b.refused+1, ingestMaxCount)
			continue
		}
		b.tokens--
		b.bytes -= float64(it.size)
		unused -= it.size
		if !it.key.IsZero() {
			b.remember(it.r.ErrID, it.key)
		}
		j.Write(it.r)
	}
	if unused > 0 {
		limit.refund(unused)
	}
	if (b.refused > 0 || b.reported > 0) && now.Sub(b.warned) >= ingestWarnEvery {
		if b.refused > 0 {
			j.Write(errlog.Record{Level: errlog.LevelWarn, Component: "fleet", Msg: fmt.Sprintf("fleet: %d error records from %s dropped", b.refused, host)})
		}
		if b.reported > 0 {
			j.Write(errlog.Record{Level: errlog.LevelWarn, Component: "fleet", Msg: fmt.Sprintf("fleet: %s reports %d error records dropped on the node", host, b.reported)})
		}
		b.refused, b.reported, b.warned = 0, 0, now
	}
	return nil
}

func sanitizeChildRecord(r errlog.Record, host, nodeID string, now time.Time, component func(string) string) (childItem, bool) {
	r.Msg, r.Stack = cutUTF8(r.Msg, 2*errlog.MaxMsg), cutUTF8(r.Stack, 2*shipStackBytes)
	r = errlog.Clean(r)
	r.Host = host
	if !childComponentRE.MatchString(r.Component) {
		r.Component = "unknown"
	}
	r.Component = component(r.Component)
	r.Msg = errlog.RedactSecrets(r.Msg)
	r.Stack = cutUTF8(errlog.RedactSecrets(r.Stack), shipStackBytes)
	origin := r.ErrID
	if !childErrIDRE.MatchString(origin) {
		origin = ""
	}
	r.ErrID = nodeErrID(nodeID, r.Component, origin, r.Msg)
	var key time.Time
	t, err := time.Parse(time.RFC3339Nano, r.Time)
	if err == nil {
		key = t
	}
	if err != nil || t.After(now.Add(ingestMaxAhead)) {
		t = now
	}
	if floor := now.Add(-ingestMaxAge); t.Before(floor) {
		t = floor
	}
	r.Time = t.UTC().Format(time.RFC3339Nano)
	r.Count = max(1, min(r.Count, ingestMaxCount))
	r.Version = cutUTF8(r.Version, ingestMaxVersion)
	fields := wireFields(r.Fields)
	delete(fields, "node_id")
	delete(fields, "origin_err_id")
	if len(fields) > errlog.MaxFields-2 {
		keys := slices.Sorted(maps.Keys(fields))
		for _, k := range keys[errlog.MaxFields-2:] {
			delete(fields, k)
		}
	}
	if fields == nil {
		fields = map[string]string{}
	}
	fields["node_id"] = nodeID
	if origin != "" {
		fields["origin_err_id"] = origin
	}
	r.Fields = fields
	b, r := fitRecord(errlog.Clean(r), "node_id", "origin_err_id")
	if b == nil {
		return childItem{}, false
	}
	return childItem{r: r, key: key, size: len(b)}, true
}

func nodeErrID(nodeID, component, childID, msg string) string {
	if childID != "" {
		return errlog.ErrID(nodeID+"\x00"+component, childID, "")
	}
	return errlog.ErrID(nodeID+"\x00"+component, errlog.Template(msg), "")
}
