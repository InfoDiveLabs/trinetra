package pluginhost

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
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
	jq := errlog.Query{}
	if q.Component != "" {
		jq = errlog.Query{Component: q.Component, Limit: protocol.MaxErrorGroups + 1}
	}
	var all []errlog.Group
	err := h.jreads.scan(func() (err error) {
		all, err = h.d.Errors.Groups(jq)
		return err
	})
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
	c, ok := h.jreads.cached(r.ErrID, h.d.Now())
	if !ok {
		err := h.jreads.scan(func() error {
			if c, ok = h.jreads.cached(r.ErrID, h.d.Now()); ok {
				return nil
			}
			d, found, err := h.d.Errors.Get(r.ErrID)
			if err != nil {
				return err
			}
			c = cachedDetail{found: found}
			if found {
				c.d = pluginErrorDetail(d)
			}
			h.jreads.store(r.ErrID, c, h.d.Now())
			return nil
		})
		if err != nil {
			return protocol.ErrorDetail{}, journalReadErr(err)
		}
	}
	if !c.found {
		return protocol.ErrorDetail{}, fmt.Errorf("no error with id %s", r.ErrID)
	}
	return clonePluginDetail(c.d), nil
}

func clonePluginDetail(d protocol.ErrorDetail) protocol.ErrorDetail {
	d.Hosts = slices.Clone(d.Hosts)
	d.Occurrences = slices.Clone(d.Occurrences)
	for i := range d.Occurrences {
		d.Occurrences[i].Fields = maps.Clone(d.Occurrences[i].Fields)
	}
	return d
}

func pluginErrorDetail(d errlog.Detail) protocol.ErrorDetail {
	latest := errlog.ForPlugin(d.Latest)
	out := protocol.ErrorDetail{ErrorGroup: pluginErrorGroup(d.Group), Stack: cutTo(latest.Stack, protocol.MaxErrorStack), Version: errlog.RedactSecrets(latest.Version),
		PluginVersion: errlog.RedactSecrets(latest.Fields[versionField]), Occurrences: []protocol.ErrorOccurrence{}}
	for _, rec := range d.Recent[:min(len(d.Recent), protocol.MaxErrorOccurrences)] {
		rec = errlog.ForPlugin(rec)
		var at int64
		if t, err := time.Parse(time.RFC3339Nano, rec.Time); err == nil {
			at = t.Unix()
		}
		out.Occurrences = append(out.Occurrences, protocol.ErrorOccurrence{Time: at, Host: errlog.RedactSecrets(rec.Host), Count: rec.Count, Fields: dropFreeText(rec.Fields)})
	}
	return fitDetail(out)
}

const (
	errorReplyBudget = protocol.MaxMessageBytes - 64<<10
	detailCacheFor   = 30 * time.Second
	notFoundCacheFor = 2 * time.Second
	maxDetailCache   = 32
	journalScanWait  = 3 * time.Second
)

var errIDShape = regexp.MustCompile(`^[0-9a-f]{12}$`)

var freeTextKeys = []string{"error", "err", "out", "body", "response", "raw"}

func dropFreeText(fields map[string]string) map[string]string {
	for k := range fields {
		l := strings.ToLower(k)
		for _, f := range freeTextKeys {
			if l == f || strings.HasSuffix(l, "_"+f) {
				delete(fields, k)
				break
			}
		}
	}
	return fields
}

type cachedDetail struct {
	at    time.Time
	d     protocol.ErrorDetail
	found bool
}

type journalReads struct {
	mu    sync.Mutex
	calls map[string][]time.Time
	cache map[string]cachedDetail
	once  sync.Once
	sem   chan struct{}
	wait  time.Duration
}

func (r *journalReads) allow(id string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string][]time.Time{}
	}
	if len(r.calls) > 64 {
		for k, ts := range r.calls {
			if len(recentCalls(ts, now)) == 0 {
				delete(r.calls, k)
			}
		}
	}
	ts := recentCalls(r.calls[id], now)
	if len(ts) >= protocol.ErrorReadsPerMinute {
		r.calls[id] = ts
		return false
	}
	r.calls[id] = append(ts, now)
	return true
}

func recentCalls(ts []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(ts) && (now.Sub(ts[i]) >= errorWindow || now.Before(ts[i])) {
		i++
	}
	return ts[i:]
}

func (r *journalReads) scan(fn func() error) error {
	r.once.Do(func() { r.sem = make(chan struct{}, 1) })
	t := time.NewTimer(cmp.Or(r.wait, journalScanWait))
	defer t.Stop()
	select {
	case r.sem <- struct{}{}:
	case <-t.C:
		return fmt.Errorf("%w: the error journal is busy; try again", protocol.ErrRateLimited)
	}
	defer func() { <-r.sem }()
	return fn()
}

func (r *journalReads) cached(id string, now time.Time) (cachedDetail, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.cache[id]
	ttl := detailCacheFor
	if !c.found {
		ttl = notFoundCacheFor
	}
	if !ok || now.Sub(c.at) >= ttl || now.Before(c.at) {
		return cachedDetail{}, false
	}
	return c, true
}

func (r *journalReads) store(id string, c cachedDetail, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil {
		r.cache = map[string]cachedDetail{}
	}
	if len(r.cache) >= maxDetailCache {
		oldest := ""
		for k, e := range r.cache {
			if now.Sub(e.at) >= detailCacheFor || now.Before(e.at) {
				delete(r.cache, k)
			} else if oldest == "" || e.at.Before(r.cache[oldest].at) {
				oldest = k
			}
		}
		if len(r.cache) >= maxDetailCache {
			delete(r.cache, oldest)
		}
	}
	c.at = now
	r.cache[id] = c
}

func (r *journalReads) cacheLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.cache)
}

func (h *Host) readGate(id, method string) error {
	if err := h.need(id, method, manifest.PermErrorsRead); err != nil {
		return err
	}
	if !h.jreads.allow(id, h.d.Now()) {
		return fmt.Errorf("%w: at most %d error journal reads a minute", protocol.ErrRateLimited, protocol.ErrorReadsPerMinute)
	}
	if h.d.Errors == nil && method == protocol.MethodErrors {
		return protocol.ErrUnavailable
	}
	return nil
}

func journalReadErr(err error) error {
	if errors.Is(err, protocol.ErrUnavailable) || errors.Is(err, protocol.ErrRateLimited) {
		return err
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
	for i, host := range g.Hosts {
		g.Hosts[i] = errlog.RedactSecrets(host)
	}
	return protocol.ErrorGroup{ErrID: g.ErrID, Component: errlog.RedactSecrets(g.Component), Level: g.Level, Message: cutTo(g.Msg, protocol.MaxErrorMessage),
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
