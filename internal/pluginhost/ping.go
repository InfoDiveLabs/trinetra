package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/icmpecho"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

const (
	pingResolveTimeout = 2 * time.Second
	pingWindow         = time.Minute
	maxPingHost        = 253
)

type pingBurst struct {
	at time.Time
	n  int
}

type pingLimiter struct {
	mu       sync.Mutex
	inflight map[string]int
	bursts   map[string][]pingBurst
}

func (l *pingLimiter) acquire(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight == nil {
		l.inflight = map[string]int{}
	}
	if l.inflight[id] >= plugin.MaxPingInflight {
		return false
	}
	l.inflight[id]++
	return true
}

func (l *pingLimiter) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight[id]--; l.inflight[id] <= 0 {
		delete(l.inflight, id)
	}
}

func (l *pingLimiter) reserve(id string, n int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bursts == nil {
		l.bursts = map[string][]pingBurst{}
	}
	kept, total := l.bursts[id][:0], n
	for _, b := range l.bursts[id] {
		if now.Sub(b.at) < pingWindow {
			kept = append(kept, b)
			total += b.n
		}
	}
	if total > plugin.PingEchoesPerMinute {
		l.bursts[id] = kept
		return false
	}
	l.bursts[id] = append(kept, pingBurst{now, n})
	return true
}

func (h *Host) pingEcho(ctx context.Context, ip net.IP, count int, timeout, interval time.Duration) ([]time.Duration, error) {
	if h.d.PingEcho != nil {
		return h.d.PingEcho(ctx, ip, count, timeout, interval)
	}
	return icmpecho.Echo(ctx, ip, count, timeout, interval)
}

func (h *Host) pingResolve(ctx context.Context, network, host string) ([]net.IP, error) {
	if h.d.PingResolve != nil {
		return h.d.PingResolve(ctx, network, host)
	}
	if network == "" {
		network = "ip"
	}
	return net.DefaultResolver.LookupIP(ctx, network, host)
}

func (h *Host) pingAfter(d time.Duration) <-chan time.Time {
	if h.d.PingAfter != nil {
		return h.d.PingAfter(d)
	}
	return time.After(d)
}

func checkPing(r plugin.PingRequest) (plugin.PingRequest, error) {
	if r.Count == 0 {
		r.Count = 1
	}
	if r.TimeoutMS == 0 {
		r.TimeoutMS = 1000
	}
	switch {
	case r.Count < 1 || r.Count > plugin.MaxPingCount:
		return r, fmt.Errorf("ping: count must be 1 to %d", plugin.MaxPingCount)
	case r.TimeoutMS < int(plugin.MinPingTimeout/time.Millisecond) || r.TimeoutMS > int(plugin.MaxPingTimeout/time.Millisecond):
		return r, fmt.Errorf("ping: timeout_ms must be %d to %d", plugin.MinPingTimeout/time.Millisecond, plugin.MaxPingTimeout/time.Millisecond)
	case r.Count*r.TimeoutMS > int(plugin.MaxPingTotal/time.Millisecond):
		return r, fmt.Errorf("ping: count x timeout_ms must be at most %d", plugin.MaxPingTotal/time.Millisecond)
	case r.Network != "" && r.Network != "ip4" && r.Network != "ip6":
		return r, errors.New(`ping: network must be "", "ip4" or "ip6"`)
	case r.Host == "":
		return r, errors.New("ping: host is required")
	case len(r.Host) > maxPingHost:
		return r, fmt.Errorf("ping: host is too long (at most %d bytes)", maxPingHost)
	}
	for i := 0; i < len(r.Host); i++ {
		if r.Host[i] < 0x21 || r.Host[i] > 0x7e {
			return r, errors.New("ping: host must be printable ASCII without spaces")
		}
	}
	return r, nil
}

func inFamily(ip net.IP, network string) bool {
	switch network {
	case "ip4":
		return ip.To4() != nil
	case "ip6":
		return ip.To4() == nil
	}
	return true
}

func (h *Host) pingTarget(r plugin.PingRequest) (net.IP, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		ips []net.IP
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ips, err := h.pingResolve(ctx, r.Network, r.Host)
		ch <- result{ips, err}
	}()
	var res result
	select {
	case res = <-ch:
	case <-h.pingAfter(pingResolveTimeout):
		return nil, fmt.Errorf("ping: resolving %q timed out after %s", r.Host, pingResolveTimeout)
	}
	if res.err != nil {
		return nil, fmt.Errorf("ping: resolving %q: %w", r.Host, res.err)
	}
	var first error
	for _, ip := range res.ips {
		if !inFamily(ip, r.Network) {
			continue
		}
		err := icmpecho.Validate(ip)
		if err == nil {
			return ip, nil
		}
		if first == nil {
			first = err
		}
	}
	if first != nil {
		return nil, fmt.Errorf("ping: %w", first)
	}
	return nil, fmt.Errorf("ping: %q has no %s address", r.Host, r.Network)
}

// Ping sends ICMP echo requests for id; the daemon owns the socket, so the plugin needs no network capability.
func (h *Host) Ping(id string, r plugin.PingRequest) (plugin.PingResponse, error) {
	if err := h.need(id, plugin.MethodPing, plugin.PermNetICMP); err != nil {
		return plugin.PingResponse{}, err
	}
	r, err := checkPing(r)
	if err != nil {
		return plugin.PingResponse{}, err
	}
	ip := net.ParseIP(r.Host)
	if ip != nil {
		if !inFamily(ip, r.Network) {
			return plugin.PingResponse{}, fmt.Errorf("ping: %s is not an %s address", r.Host, r.Network)
		}
		if err := icmpecho.Validate(ip); err != nil {
			return plugin.PingResponse{}, fmt.Errorf("ping: %w", err)
		}
	}
	if !h.ping.acquire(id) {
		return plugin.PingResponse{}, errors.New("ping: too many pings in flight")
	}
	defer h.ping.release(id)
	if !h.ping.reserve(id, r.Count, h.d.Now()) {
		return plugin.PingResponse{}, fmt.Errorf("ping: rate limited to %d echoes a minute", plugin.PingEchoesPerMinute)
	}
	if ip == nil {
		if ip, err = h.pingTarget(r); err != nil {
			return plugin.PingResponse{}, err
		}
	}
	timeout := time.Duration(r.TimeoutMS) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), plugin.MaxPingTotal+2*time.Second)
	defer cancel()
	rtts, err := h.pingEcho(ctx, ip, r.Count, timeout, plugin.PingInterval)
	if err != nil {
		return plugin.PingResponse{}, fmt.Errorf("ping: %w", err)
	}
	out := plugin.PingResponse{Addr: ip.String(), Sent: r.Count, RTTMicros: make([]int64, len(rtts))}
	for i, d := range rtts {
		out.RTTMicros[i] = -1
		if d >= 0 {
			out.RTTMicros[i] = d.Microseconds()
			out.Received++
		}
	}
	return out, nil
}
