package pluginhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Errors returns the newest error groups, without stacks, for an errors.read holder.
func (h *Host) Errors(id string, q protocol.ErrorsQuery) (protocol.ErrorsResponse, error) {
	if err := h.readGate(id, protocol.MethodErrors); err != nil {
		return protocol.ErrorsResponse{}, err
	}
	all, err := h.d.Errors.Groups(errlog.Query{})
	if err != nil {
		return protocol.ErrorsResponse{}, journalReadErr(err)
	}
	limit := q.Limit
	if limit <= 0 || limit > protocol.MaxErrorGroups {
		limit = protocol.MaxErrorGroups
	}
	resp := protocol.ErrorsResponse{Groups: []protocol.ErrorGroup{}, Env: h.errorEnv()}
	size := encodedLen(resp)
	for _, g := range all {
		if g.Last.Unix() < q.Since || !matchComponent(g.Component, q.Component) {
			continue
		}
		if len(resp.Groups) == limit {
			resp.Truncated = true
			break
		}
		pg := pluginErrorGroup(g)
		n := encodedLen(pg) + 1
		if size+n > errorReplyBudget {
			resp.Truncated = true
			break
		}
		size += n
		resp.Groups = append(resp.Groups, pg)
	}
	return resp, nil
}

// Error returns one error group with its stack and newest occurrences for an errors.read holder.
func (h *Host) Error(id string, r protocol.ErrorRequest) (protocol.ErrorDetail, error) {
	if err := h.readGate(id, protocol.MethodError); err != nil {
		return protocol.ErrorDetail{}, err
	}
	if !errIDShape.MatchString(r.ErrID) {
		return protocol.ErrorDetail{}, fmt.Errorf("invalid error id %.40q", r.ErrID)
	}
	if h.d.Errors == nil {
		return protocol.ErrorDetail{}, protocol.ErrUnavailable
	}
	d, ok, err := h.d.Errors.Get(r.ErrID)
	if err != nil {
		return protocol.ErrorDetail{}, journalReadErr(err)
	}
	if !ok {
		return protocol.ErrorDetail{}, fmt.Errorf("no error with id %s", r.ErrID)
	}
	latest := errlog.ForPlugin(d.Latest)
	out := protocol.ErrorDetail{ErrorGroup: pluginErrorGroup(d.Group), Stack: cutTo(latest.Stack, protocol.MaxErrorStack), Version: latest.Version,
		PluginVersion: latest.Fields[versionField], Occurrences: []protocol.ErrorOccurrence{}}
	for _, rec := range d.Recent[:min(len(d.Recent), protocol.MaxErrorOccurrences)] {
		rec = errlog.ForPlugin(rec)
		var at int64
		if t, err := time.Parse(time.RFC3339Nano, rec.Time); err == nil {
			at = t.Unix()
		}
		out.Occurrences = append(out.Occurrences, protocol.ErrorOccurrence{Time: at, Host: rec.Host, Count: rec.Count, Fields: rec.Fields})
	}
	return fitDetail(out), nil
}

const errorReplyBudget = protocol.MaxMessageBytes - 64<<10

var errIDShape = regexp.MustCompile(`^[0-9a-f]{12}$`)

type readLimiter struct {
	mu  sync.Mutex
	win map[string]*errWindow
}

func (l *readLimiter) allow(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.win == nil {
		l.win = map[string]*errWindow{}
	}
	if len(l.win) > 64 {
		for k, w := range l.win {
			if now.Sub(w.start) >= errorWindow || now.Before(w.start) {
				delete(l.win, k)
			}
		}
	}
	w := l.win[id]
	if w == nil || now.Sub(w.start) >= errorWindow || now.Before(w.start) {
		w = &errWindow{start: now}
		l.win[id] = w
	}
	if w.n >= protocol.ErrorReadsPerMinute {
		return false
	}
	w.n++
	return true
}

func (h *Host) readGate(id, method string) error {
	if err := h.need(id, method, manifest.PermErrorsRead); err != nil {
		return err
	}
	if !h.errReads.allow(id, h.d.Now()) {
		return fmt.Errorf("%w: at most %d error journal reads a minute", protocol.ErrRateLimited, protocol.ErrorReadsPerMinute)
	}
	if h.d.Errors == nil && method == protocol.MethodErrors {
		return protocol.ErrUnavailable
	}
	return nil
}

func journalReadErr(err error) error {
	if errors.Is(err, protocol.ErrUnavailable) {
		return protocol.ErrUnavailable
	}
	return fmt.Errorf("%w: the error journal could not be read", protocol.ErrUnavailable)
}

func (h *Host) errorEnv() protocol.ErrorEnv {
	env := protocol.ErrorEnv{Version: h.d.CoreVersion, OS: runtime.GOOS, Arch: runtime.GOARCH}
	if h.d.Isolation != nil {
		env.Isolation = h.d.Isolation()
	}
	return env
}

func matchComponent(c, want string) bool {
	return want == "" || c == want || strings.HasPrefix(c, want+":")
}

func pluginErrorGroup(g errlog.Group) protocol.ErrorGroup {
	g = errlog.ForPluginGroup(g)
	return protocol.ErrorGroup{ErrID: g.ErrID, Component: g.Component, Level: g.Level, Message: cutTo(g.Msg, protocol.MaxErrorMessage),
		Hosts: g.Hosts, Count: g.Count, First: g.First.Unix(), Last: g.Last.Unix(), Panic: g.Panic}
}

func encodedLen(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return errorReplyBudget
	}
	return len(b)
}

func fitDetail(d protocol.ErrorDetail) protocol.ErrorDetail {
	for i := len(d.Occurrences) - 1; i >= 0 && encodedLen(d) > errorReplyBudget; i-- {
		d.Occurrences[i].Fields = nil
	}
	if excess := encodedLen(d) - errorReplyBudget; excess > 0 {
		d.Stack = cutTo(d.Stack, len(d.Stack)-excess)
	}
	return d
}
