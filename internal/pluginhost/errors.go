package pluginhost

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	errorWindow   = time.Minute
	maxErrorFrame = 256
	versionField  = "plugin_version"
	redactedValue = "[redacted]"

	maxPluginRecord   = 16 << 10
	pluginRecordSlack = 1 << 10
	pluginBytesPerMin = 256 << 10
)

// ErrorJournal is the daemon's error journal: plugin records go in through Write, errors.read holders read Groups and Get.
type ErrorJournal interface {
	Write(errlog.Record)
	Groups(errlog.Query) ([]errlog.Group, error)
	Get(errID string) (errlog.Detail, bool, error)
}

type errWindow struct {
	start             time.Time
	n, bytes, dropped int
}

type errorLimiter struct {
	mu    sync.Mutex
	win   map[string]*errWindow
	emit  func(id string, dropped int)
	after func(d time.Duration, fn func())
}

func newErrorLimiter(emit func(id string, dropped int)) *errorLimiter {
	return &errorLimiter{win: map[string]*errWindow{}, emit: emit, after: afterOnce}
}

func afterOnce(d time.Duration, fn func()) {
	safego.Once("plugins:errors", func(ctx context.Context) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			fn()
		case <-ctx.Done():
		}
	})
}

func (l *errorLimiter) reserve(id string, now time.Time) (*errWindow, bool) {
	l.mu.Lock()
	w := l.win[id]
	flush := 0
	if w != nil && (now.Sub(w.start) >= errorWindow || now.Before(w.start)) {
		flush, w = w.dropped, nil
	}
	if w == nil {
		w = &errWindow{start: now}
		l.win[id] = w
	}
	ok := w.n < protocol.ErrorReportsPerMinute && w.bytes+maxPluginRecord <= pluginBytesPerMin
	if ok {
		w.n++
		w.bytes += maxPluginRecord
	} else {
		l.drop(id, w, now)
	}
	l.mu.Unlock()
	if flush > 0 {
		l.emit(id, flush)
	}
	return w, ok
}

func (l *errorLimiter) settle(w *errWindow, size int) {
	l.mu.Lock()
	w.bytes -= maxPluginRecord - min(size, maxPluginRecord)
	l.mu.Unlock()
}

func (l *errorLimiter) drop(id string, w *errWindow, now time.Time) {
	w.dropped++
	if w.dropped == 1 {
		l.after(w.start.Add(errorWindow).Sub(now), func() { l.close(id, w) })
	}
}

func (l *errorLimiter) close(id string, w *errWindow) {
	l.mu.Lock()
	n := 0
	if l.win[id] == w {
		n = w.dropped
		delete(l.win, id)
	}
	l.mu.Unlock()
	if n > 0 {
		l.emit(id, n)
	}
}

func (l *errorLimiter) forget(id string) {
	l.mu.Lock()
	delete(l.win, id)
	l.mu.Unlock()
}

type errorSink struct {
	j       ErrorJournal
	version func(id string) string
	now     func() time.Time
	lim     *errorLimiter
	built   atomic.Int64
}

func newErrorSink(j ErrorJournal, version func(string) string, now func() time.Time) *errorSink {
	s := &errorSink{j: j, version: version, now: now}
	s.lim = newErrorLimiter(func(id string, n int) {
		s.j.Write(s.build(id, errlog.LevelWarn, fmt.Sprintf("plugin %s: %d records dropped (rate or size budget)", id, n), "", "", nil))
	})
	return s
}

func (s *errorSink) report(id, level, msg, stack, frame string, fields map[string]string) {
	if s == nil || s.j == nil {
		return
	}
	w, ok := s.lim.reserve(id, s.now())
	if !ok {
		return
	}
	r := s.build(id, level, msg, stack, frame, fields)
	s.lim.settle(w, encodedSize(r))
	s.j.Write(r)
}

func (s *errorSink) build(id, level, msg, stack, frame string, fields map[string]string) errlog.Record {
	s.built.Add(1)
	component := "plugin:" + id
	r := errlog.Clean(errlog.Record{Level: level, Component: component, Msg: cleanLog(cutTo(msg, 4*errlog.MaxMsg)), Stack: cutTo(stack, errlog.MaxStack+utf8.UTFMax)})
	r.Msg = errlog.RedactSecrets(r.Msg)
	r.Stack = errlog.RedactSecrets(r.Stack)
	r.Fields = pluginFields(fields)
	if v := s.version(id); v != "" {
		r.Fields[versionField] = v
	}
	r = errlog.Clean(r)
	tmpl := errlog.Template(r.Msg)
	if r.Stack != "" {
		tmpl = "panic"
	}
	if len(frame) > maxErrorFrame {
		frame = frame[:maxErrorFrame]
	}
	r.ErrID = errlog.ErrID(component, tmpl, frame)
	return fitRecord(r)
}

func encodedSize(r errlog.Record) int {
	b, err := json.Marshal(r)
	if err != nil {
		return maxPluginRecord
	}
	return len(b)
}

func fitRecord(r errlog.Record) errlog.Record {
	limit := maxPluginRecord - pluginRecordSlack
	excess := encodedSize(r) - limit
	if excess <= 0 {
		return r
	}
	keys := make([]string, 0, len(r.Fields))
	for k := range r.Fields {
		if k != versionField {
			keys = append(keys, k)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	for _, k := range keys {
		if excess <= 0 {
			break
		}
		excess -= quotedLen(k) + quotedLen(r.Fields[k]) + 2
		delete(r.Fields, k)
	}
	if excess = encodedSize(r) - limit; excess <= 0 {
		return r
	}
	r.Stack = fitString(r.Stack, excess)
	if excess = encodedSize(r) - limit; excess <= 0 {
		return r
	}
	r.Msg = fitString(r.Msg, excess)
	return r
}

func fitString(s string, excess int) string {
	target := quotedLen(s) - excess
	lo, hi := 0, len(s)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if quotedLen(cutTo(s, mid)) <= target {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return cutTo(s, lo)
}

func quotedLen(s string) int {
	b, _ := json.Marshal(s)
	return len(b)
}

func cutTo(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func pluginFields(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		if fieldKeyOK(k) && !reservedKey(k) && errlog.RedactSecrets(k) == k {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), protocol.MaxErrorFields)+1)
	for _, k := range keys[:min(len(keys), protocol.MaxErrorFields)] {
		if secretFieldKey(k) {
			out[k] = redactedValue
			continue
		}
		v := stripControls(cutTo(in[k], 2*errlog.MaxFieldValue))
		out[k] = cutTo(errlog.RedactSecrets(v), errlog.MaxFieldValue)
	}
	return out
}

func reservedKey(k string) bool {
	l := strings.ToLower(k)
	return l == versionField || strings.HasSuffix(l, "_tail") || strings.Contains(l, "argv")
}

func secretFieldKey(k string) bool {
	l := strings.ToLower(k)
	switch l {
	case "key", "sig", "signature":
		return true
	}
	for _, w := range []string{"pass", "pwd", "secret", "token", "auth", "credential", "cookie", "session", "dsn", "apikey", "privatekey", "private_key"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return strings.HasSuffix(l, "_key") || strings.HasSuffix(l, "-key") || strings.HasSuffix(l, ".key")
}

func stripControls(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && c != '\n' && c != '\t' || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
}

func fieldKeyOK(k string) bool {
	if k == "" || len(k) > errlog.MaxFieldKey {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func (h *Host) pluginVersion(id string) string {
	if inv := h.inventory(); inv != nil {
		if p, ok := inv.Get(id); ok {
			if p.Version != "" {
				return p.Version
			}
			return p.Manifest.Version
		}
	}
	return ""
}

// ReportError records a plugin's error report in the error journal; any plugin that completed hello may report, whatever host_api it declares.
func (h *Host) ReportError(id string, r protocol.ErrorReport) error {
	if err := h.helloed(id); err != nil {
		return err
	}
	if h.d.Errors == nil {
		return protocol.ErrUnavailable
	}
	h.errs.report(id, errlog.LevelError, r.Message, r.Stack, r.Frame, r.Fields)
	return nil
}
