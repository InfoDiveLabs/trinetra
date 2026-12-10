package pluginhost

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	errorWindow   = time.Minute
	maxErrorFrame = 256
	versionField  = "plugin_version"
)

// ErrorJournal is the daemon's error journal: plugin records go in through Write, errors.read holders read Groups and Get.
type ErrorJournal interface {
	Write(errlog.Record)
	Groups(errlog.Query) ([]errlog.Group, error)
	Get(errID string) (errlog.Detail, bool, error)
}

type errWindow struct {
	start      time.Time
	n, dropped int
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

func (l *errorLimiter) allow(id string, now time.Time) bool {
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
	ok := w.n < protocol.ErrorReportsPerMinute
	if ok {
		w.n++
	} else {
		w.dropped++
		if w.dropped == 1 {
			l.after(w.start.Add(errorWindow).Sub(now), func() { l.close(id, w) })
		}
	}
	l.mu.Unlock()
	if flush > 0 {
		l.emit(id, flush)
	}
	return ok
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
}

func newErrorSink(j ErrorJournal, version func(string) string, now func() time.Time) *errorSink {
	s := &errorSink{j: j, version: version, now: now}
	s.lim = newErrorLimiter(func(id string, n int) {
		s.write(id, errlog.LevelWarn, fmt.Sprintf("%d error reports dropped", n), "", "", nil)
	})
	return s
}

func (s *errorSink) report(id, level, msg, stack, frame string, fields map[string]string) {
	if s == nil || s.j == nil || !s.lim.allow(id, s.now()) {
		return
	}
	s.write(id, level, msg, stack, frame, fields)
}

func (s *errorSink) write(id, level, msg, stack, frame string, fields map[string]string) {
	component := "plugin:" + id
	r := errlog.Clean(errlog.Record{Level: level, Component: component, Msg: cleanLog(msg), Stack: stack, Fields: pluginFields(fields)})
	r.Msg = errlog.RedactSecrets(r.Msg)
	r.Stack = errlog.RedactSecrets(r.Stack)
	if r.Fields == nil {
		r.Fields = map[string]string{}
	}
	for k, v := range r.Fields {
		r.Fields[k] = errlog.RedactSecrets(v)
	}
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
	s.j.Write(r)
}

func pluginFields(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		if fieldKeyOK(k) && k != versionField {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), protocol.MaxErrorFields))
	for _, k := range keys[:min(len(keys), protocol.MaxErrorFields)] {
		out[k] = in[k]
	}
	return out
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

// Errors returns the newest error groups for an errors.read holder.
func (h *Host) Errors(id string, q protocol.ErrorsQuery) (protocol.ErrorsResponse, error) {
	if err := h.need(id, protocol.MethodErrors, manifest.PermErrorsRead); err != nil {
		return protocol.ErrorsResponse{}, err
	}
	return protocol.ErrorsResponse{}, protocol.ErrUnavailable
}

// Error returns one error group with its stack for an errors.read holder.
func (h *Host) Error(id string, r protocol.ErrorRequest) (protocol.ErrorDetail, error) {
	if err := h.need(id, protocol.MethodError, manifest.PermErrorsRead); err != nil {
		return protocol.ErrorDetail{}, err
	}
	return protocol.ErrorDetail{}, protocol.ErrUnavailable
}
