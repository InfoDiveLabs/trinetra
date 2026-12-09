package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const catalogProbe = 64

// capPair is a consumer and the capability key it requires; each key has one bound provider.
type capPair struct{ consumer, key string }

type capBucket struct {
	tokens   float64
	at       time.Time
	provider string
}

// capSlot is a consumer and the provider it calls; the in-flight cap covers every capability between them.
type capSlot struct{ consumer, provider string }

type capSlotState struct {
	n    int
	gone bool
}

type capLimiter struct {
	mu       sync.Mutex
	pairs    map[capPair]*capBucket
	slots    map[capSlot]*capSlotState
	errs     map[string]int64
	rejected map[string]int64
}

// take spends one token of the pair's bucket; nothing is spent on a refusal.
func (l *capLimiter) take(p capPair, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pairs == nil {
		l.pairs = map[capPair]*capBucket{}
	}
	b := l.pairs[p]
	if b == nil {
		b = &capBucket{tokens: protocol.CapCallsPerMinute, at: now}
		l.pairs[p] = b
	}
	if now.After(b.at) {
		b.tokens = min(protocol.CapCallsPerMinute, b.tokens+now.Sub(b.at).Seconds()*protocol.CapCallsPerMinute/60)
		b.at = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// acquire takes one of the MaxCapInflight slots between a consumer and a provider.
func (l *capLimiter) acquire(s capSlot) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slots == nil {
		l.slots = map[capSlot]*capSlotState{}
	}
	st := l.slots[s]
	if st == nil {
		st = &capSlotState{}
		l.slots[s] = st
	}
	st.gone = false
	if st.n >= protocol.MaxCapInflight {
		return false
	}
	st.n++
	return true
}

func (l *capLimiter) release(s capSlot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.slots[s]; st != nil && st.n > 0 {
		if st.n--; st.n == 0 && st.gone {
			delete(l.slots, s)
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
		if p.consumer == id || b.provider == id {
			delete(l.pairs, p)
		}
	}
	for sl, st := range l.slots {
		if sl.consumer != id && sl.provider != id {
			continue
		}
		if st.n > 0 {
			st.gone = true
		} else {
			delete(l.slots, sl)
		}
	}
	delete(l.errs, id)
	delete(l.rejected, id)
}

// limitPair returns the limiter key for ref when id's manifest requires it; nothing is keyed by text a consumer made up.
func (h *Host) limitPair(id, ref string) (capPair, bool) {
	r, err := manifest.ParseCapRef(ref)
	inv := h.inventory()
	if err != nil || inv == nil {
		return capPair{}, false
	}
	p, ok := inv.Get(id)
	if !ok {
		return capPair{}, false
	}
	for _, q := range p.Manifest.Requires {
		if qr, err := manifest.ParseCapRef(q.Capability); err == nil && qr.Key() == r.Key() {
			return capPair{id, r.Key()}, true
		}
	}
	return capPair{}, false
}

func rateLimitedErr(key string) error {
	return fmt.Errorf("%w: calls to %s are limited to %d a minute and %d at a time", protocol.ErrRateLimited, key, protocol.CapCallsPerMinute, protocol.MaxCapInflight)
}

func (h *Host) missingMethod(b capability.Bound, method string) error {
	key := b.Contract.Capability
	if h.d.Catalog != nil && b.Contract.Minor >= 0 {
		if cat := h.d.Catalog(); cat != nil {
			ref, _ := manifest.ParseCapKey(key)
			for m := b.Contract.Minor + 1; m <= b.Contract.Minor+catalogProbe; m++ {
				c, _, ok := cat.Contract(key, m)
				if !ok {
					continue
				}
				if d, ok := c.Method(method); ok {
					return fmt.Errorf("%w: provider implements %s.%d, method needs %d.%d", protocol.ErrUnavailable, key, b.Contract.Minor, ref.Major, d.Since)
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
	if len(s) <= protocol.MaxProviderError {
		return s
	}
	n := protocol.MaxProviderError
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// serveError maps what the relay returned to what the consumer may see; it never names the provider.
func (h *Host) serveError(provider string, err error) error {
	var re *remoteError
	switch {
	case errors.Is(err, protocol.ErrDeadline), errors.As(err, &re) && strings.HasPrefix(re.msg, protocol.ErrDeadline.Error()):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: the provider did not answer within %v", protocol.ErrDeadline, protocol.CapCallTimeout)
	case errors.Is(err, protocol.ErrBusy):
		h.capCalls.count(provider, true)
		return fmt.Errorf("%w: the provider is busy with other calls", protocol.ErrRateLimited)
	case errors.Is(err, protocol.ErrNotRunning):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: the provider is not running", protocol.ErrUnavailable)
	case errors.As(err, &re):
		h.capCalls.count(provider, false)
		return fmt.Errorf("%w: %s", protocol.ErrProvider, cutProviderError(re.msg))
	}
	h.capCalls.count(provider, false)
	return fmt.Errorf("%w: the provider call failed", protocol.ErrProvider)
}

// CallCapability relays a contracted method call from id to its bound provider, checking the request and the response against the contract.
func (h *Host) CallCapability(ctx context.Context, id string, r protocol.CapCallRequest) (protocol.CapCallResponse, error) {
	if err := h.need(id, protocol.MethodCallCapability); err != nil {
		return protocol.CapCallResponse{}, err
	}
	pair, tracked := h.limitPair(id, r.Capability)
	if tracked {
		if !h.capCalls.take(pair, h.d.Now()) {
			h.capCalls.refuse(pair)
			return protocol.CapCallResponse{}, rateLimitedErr(pair.key)
		}
	}
	b, err := h.needCap(id, protocol.MethodCallCapability, r.Capability)
	if err != nil {
		return protocol.CapCallResponse{}, err
	}
	if tracked {
		h.capCalls.note(pair, b.Provider)
	}
	slot := capSlot{id, b.Provider}
	if !h.capCalls.acquire(slot) {
		h.capCalls.count(b.Provider, true)
		return protocol.CapCallResponse{}, fmt.Errorf("%w: at most %d calls to one provider at a time", protocol.ErrBusy, protocol.MaxCapInflight)
	}
	defer h.capCalls.release(slot)
	key := b.Contract.Capability
	decl, ok := b.Contract.Method(r.Method)
	if !ok {
		return protocol.CapCallResponse{}, h.missingMethod(b, r.Method)
	}
	if err := h.need(id, protocol.MethodCallCapability, decl.RequiresPermissions...); err != nil {
		return protocol.CapCallResponse{}, err
	}
	if len(r.Request) > protocol.MaxCapPayload {
		return protocol.CapCallResponse{}, fmt.Errorf("%w: request is larger than %d bytes", protocol.ErrTooLarge, protocol.MaxCapPayload)
	}
	if err := decl.Request.Validate(r.Request); err != nil {
		return protocol.CapCallResponse{}, fmt.Errorf("%s.%s request: %v", key, decl.Method, err)
	}
	if !h.d.Registrar.Helloed(b.Provider) {
		if b.Official {
			return protocol.CapCallResponse{}, fmt.Errorf("%w: provider %s is not running", protocol.ErrUnavailable, b.Provider)
		}
		return protocol.CapCallResponse{}, fmt.Errorf("%w: the provider is not running", protocol.ErrUnavailable)
	}
	if h.d.Serve == nil {
		return protocol.CapCallResponse{}, protocol.ErrUnavailable
	}
	resp, err := h.d.Serve(ctx, b.Provider, protocol.ServeRequest{Capability: key, Method: decl.Method, CallerID: id, Request: r.Request})
	if err != nil {
		return protocol.CapCallResponse{}, h.serveError(b.Provider, err)
	}
	if len(resp) > protocol.MaxCapPayload {
		h.capCalls.count(b.Provider, false)
		return protocol.CapCallResponse{}, fmt.Errorf("%w: the response is larger than %d bytes", protocol.ErrProvider, protocol.MaxCapPayload)
	}
	if err := decl.Response.Validate(resp); err != nil {
		h.capCalls.count(b.Provider, false)
		return protocol.CapCallResponse{}, fmt.Errorf("%w: the response does not match the %s.%s contract", protocol.ErrProvider, key, decl.Method)
	}
	return protocol.CapCallResponse{Response: resp}, nil
}
