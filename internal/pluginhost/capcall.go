package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
)

const catalogProbe = 64

// capPair is a consumer and the capability key it requires; each key has one bound provider.
type capPair struct{ consumer, key string }

type capBucket struct {
	tokens   float64
	at       time.Time
	inflight int
	provider string
	gone     bool
}

type capLimiter struct {
	mu       sync.Mutex
	pairs    map[capPair]*capBucket
	errs     map[string]int64
	rejected map[string]int64
}

// take spends one token of the pair's bucket and, when slot is set, one of its in-flight slots; nothing is spent on a refusal.
func (l *capLimiter) take(p capPair, now time.Time, slot bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pairs == nil {
		l.pairs = map[capPair]*capBucket{}
	}
	b := l.pairs[p]
	if b == nil {
		b = &capBucket{tokens: plugin.CapCallsPerMinute, at: now}
		l.pairs[p] = b
	}
	b.gone = false
	if now.After(b.at) {
		b.tokens = min(plugin.CapCallsPerMinute, b.tokens+now.Sub(b.at).Seconds()*plugin.CapCallsPerMinute/60)
		b.at = now
	}
	if (slot && b.inflight >= plugin.MaxCapInflight) || b.tokens < 1 {
		return false
	}
	b.tokens--
	if slot {
		b.inflight++
	}
	return true
}

func (l *capLimiter) release(p capPair) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.pairs[p]; b != nil && b.inflight > 0 {
		if b.inflight--; b.inflight == 0 && b.gone {
			delete(l.pairs, p)
		}
	}
}

func (l *capLimiter) note(p capPair, provider string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.pairs[p]; b != nil {
		b.provider = provider
	}
}

// refuse counts a limit refusal on the provider last seen behind p.
func (l *capLimiter) refuse(p capPair) {
	l.mu.Lock()
	provider := ""
	if b := l.pairs[p]; b != nil {
		provider = b.provider
	}
	l.mu.Unlock()
	if provider != "" {
		l.count(provider, true)
	}
}

func (l *capLimiter) count(provider string, rejected bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := &l.errs
	if rejected {
		m = &l.rejected
	}
	if *m == nil {
		*m = map[string]int64{}
	}
	(*m)[provider]++
}

// ServeStats returns how many calls to provider failed and how many were refused by a limit since the daemon started.
func (h *Host) ServeStats(provider string) (errs, rejected int64) {
	h.capCalls.mu.Lock()
	defer h.capCalls.mu.Unlock()
	return h.capCalls.errs[provider], h.capCalls.rejected[provider]
}

// ForgetCalls drops the limiter state and counters that involve id.
func (h *Host) ForgetCalls(id string) {
	l := &h.capCalls
	l.mu.Lock()
	defer l.mu.Unlock()
	for p, b := range l.pairs {
		if p.consumer != id && b.provider != id {
			continue
		}
		if b.inflight > 0 {
			b.gone = true
		} else {
			delete(l.pairs, p)
		}
	}
	delete(l.errs, id)
	delete(l.rejected, id)
}

// limitPair returns the limiter key for ref when id's manifest requires it; nothing is keyed by text a consumer made up.
func (h *Host) limitPair(id, ref string) (capPair, bool) {
	r, err := plugin.ParseCapRef(ref)
	inv := h.inventory()
	if err != nil || inv == nil {
		return capPair{}, false
	}
	p, ok := inv.Get(id)
	if !ok {
		return capPair{}, false
	}
	for _, q := range p.Manifest.Requires {
		if qr, err := plugin.ParseCapRef(q.Capability); err == nil && qr.Key() == r.Key() {
			return capPair{id, r.Key()}, true
		}
	}
	return capPair{}, false
}

func rateLimitedErr(key string) error {
	return fmt.Errorf("%w: calls to %s are limited to %d a minute and %d at a time", plugin.ErrRateLimited, key, plugin.CapCallsPerMinute, plugin.MaxCapInflight)
}

func (h *Host) missingMethod(b capability.Bound, method string) error {
	key := b.Contract.Capability
	if h.d.Catalog != nil && b.Contract.Minor >= 0 {
		if cat := h.d.Catalog(); cat != nil {
			ref, _ := plugin.ParseCapKey(key)
			for m := b.Contract.Minor + 1; m <= b.Contract.Minor+catalogProbe; m++ {
				c, _, ok := cat.Contract(key, m)
				if !ok {
					continue
				}
				if d, ok := c.Method(method); ok {
					return fmt.Errorf("%w: provider implements %s.%d, method needs %d.%d", plugin.ErrUnavailable, key, b.Contract.Minor, ref.Major, d.Since)
				}
			}
		}
	}
	return fmt.Errorf("%s has no method %.64q", key, method)
}

func cutProviderError(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= plugin.MaxProviderError {
		return s
	}
	n := plugin.MaxProviderError
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// serveError maps what the relay returned to what the consumer may see; it never names the provider.
func (h *Host) serveError(provider string, err error) error {
	var re *remoteError
	switch {
	case errors.Is(err, plugin.ErrDeadline), errors.As(err, &re) && strings.HasPrefix(re.msg, plugin.ErrDeadline.Error()):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: the provider did not answer within %v", plugin.ErrDeadline, plugin.CapCallTimeout)
	case errors.Is(err, plugin.ErrBusy):
		h.capCalls.count(provider, true)
		return fmt.Errorf("%w: the provider is busy with other calls", plugin.ErrRateLimited)
	case errors.Is(err, plugin.ErrNotRunning):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: the provider is not running", plugin.ErrUnavailable)
	case errors.As(err, &re):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: %s", plugin.ErrProvider, cutProviderError(re.msg))
	}
	h.capCalls.count(provider, false)
	return fmt.Errorf("%w: the provider call failed", plugin.ErrProvider)
}

// CallCapability relays a contracted method call from id to its bound provider, checking the request and the response against the contract.
func (h *Host) CallCapability(ctx context.Context, id string, r plugin.CapCallRequest) (plugin.CapCallResponse, error) {
	if err := h.need(id, plugin.MethodCallCapability); err != nil {
		return plugin.CapCallResponse{}, err
	}
	pair, tracked := h.limitPair(id, r.Capability)
	if tracked {
		if !h.capCalls.take(pair, h.d.Now(), true) {
			h.capCalls.refuse(pair)
			return plugin.CapCallResponse{}, rateLimitedErr(pair.key)
		}
		defer h.capCalls.release(pair)
	}
	b, err := h.needCap(id, plugin.MethodCallCapability, r.Capability)
	if err != nil {
		return plugin.CapCallResponse{}, err
	}
	if tracked {
		h.capCalls.note(pair, b.Provider)
	}
	key := b.Contract.Capability
	decl, ok := b.Contract.Method(r.Method)
	if !ok {
		return plugin.CapCallResponse{}, h.missingMethod(b, r.Method)
	}
	if err := h.need(id, plugin.MethodCallCapability, decl.RequiresPermissions...); err != nil {
		return plugin.CapCallResponse{}, err
	}
	if len(r.Request) > plugin.MaxCapPayload {
		return plugin.CapCallResponse{}, fmt.Errorf("%w: request is larger than %d bytes", plugin.ErrTooLarge, plugin.MaxCapPayload)
	}
	if err := decl.Request.Validate(r.Request); err != nil {
		return plugin.CapCallResponse{}, fmt.Errorf("%s.%s request: %v", key, decl.Method, err)
	}
	if !h.d.Registrar.Helloed(b.Provider) {
		if b.Official {
			return plugin.CapCallResponse{}, fmt.Errorf("%w: provider %s is not running", plugin.ErrUnavailable, b.Provider)
		}
		return plugin.CapCallResponse{}, fmt.Errorf("%w: the provider is not running", plugin.ErrUnavailable)
	}
	if h.d.Serve == nil {
		return plugin.CapCallResponse{}, plugin.ErrUnavailable
	}
	resp, err := h.d.Serve(ctx, b.Provider, plugin.ServeRequest{Capability: key, Method: decl.Method, CallerID: id, Request: r.Request})
	if err != nil {
		return plugin.CapCallResponse{}, h.serveError(b.Provider, err)
	}
	if len(resp) > plugin.MaxCapPayload {
		h.capCalls.count(b.Provider, false)
		return plugin.CapCallResponse{}, fmt.Errorf("%w: the response is larger than %d bytes", plugin.ErrProvider, plugin.MaxCapPayload)
	}
	if err := decl.Response.Validate(resp); err != nil {
		h.capCalls.count(b.Provider, false)
		return plugin.CapCallResponse{}, fmt.Errorf("%w: the response does not match the %s.%s contract", plugin.ErrProvider, key, decl.Method)
	}
	return plugin.CapCallResponse{Response: resp}, nil
}
