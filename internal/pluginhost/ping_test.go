package pluginhost

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type pingRig struct {
	h     *Host
	reg   *Registrar
	inv   *fakeInv
	mu    sync.Mutex
	now   time.Time
	calls []pingCall
	gate  chan struct{}
	enter chan struct{}
	dns   func(ctx context.Context, network, host string) ([]net.IP, error)
	timer chan time.Time
}

type pingCall struct {
	ip       net.IP
	count    int
	timeout  time.Duration
	interval time.Duration
}

func newPingRig(t *testing.T) *pingRig {
	t.Helper()
	r := &pingRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: time.Unix(1_800_000_000, 0), timer: make(chan time.Time)}
	r.h = NewHost(HostDeps{
		Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg,
		Now: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		PingEcho: func(ctx context.Context, ip net.IP, count int, timeout, interval time.Duration) ([]time.Duration, error) {
			r.mu.Lock()
			r.calls = append(r.calls, pingCall{ip, count, timeout, interval})
			gate, enter := r.gate, r.enter
			r.mu.Unlock()
			if enter != nil {
				enter <- struct{}{}
			}
			if gate != nil {
				<-gate
			}
			out := make([]time.Duration, count)
			for i := range out {
				out[i] = time.Duration(i+1) * time.Millisecond
			}
			if count > 1 {
				out[count-1] = -1
			}
			return out, nil
		},
		PingResolve: func(ctx context.Context, network, host string) ([]net.IP, error) {
			if r.dns == nil {
				return nil, errors.New("no resolver")
			}
			return r.dns(ctx, network, host)
		},
		PingAfter: func(time.Duration) <-chan time.Time { return r.timer },
	})
	return r
}

func (r *pingRig) enable(t *testing.T, id, hostAPI string, perms ...manifest.Permission) {
	t.Helper()
	p := enabledPlugin(id, perms...)
	p.Manifest.HostAPI = hostAPI
	r.inv.add(p)
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func (r *pingRig) echoCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func TestPingNeedsPermission(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermMetricsRead)
	_, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || r.echoCalls() != 0 {
		t.Fatalf("err=%v calls=%d", err, r.echoCalls())
	}
	if protocol.AllowedMethods([]manifest.Permission{manifest.PermMetricsRead})[protocol.MethodPing] || !protocol.AllowedMethods([]manifest.Permission{manifest.PermNetICMP})[protocol.MethodPing] {
		t.Fatal("MethodPermissions[Ping] wrong")
	}
}

func TestPingNeedsHostAPI12(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "old", "^1.1", manifest.PermNetICMP)
	_, err := r.h.Ping("old", protocol.PingRequest{Host: "127.0.0.1"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "Plugin.Ping needs host_api ^1.2") || r.echoCalls() != 0 {
		t.Fatalf("err=%v calls=%d", err, r.echoCalls())
	}
}

func TestPingSuccessAndDefaults(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	resp, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1", Count: 3})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Addr != "127.0.0.1" || resp.Sent != 3 || resp.Received != 2 || len(resp.RTTMicros) != 3 || resp.RTTMicros[0] != 1000 || resp.RTTMicros[2] != -1 {
		t.Fatalf("%+v", resp)
	}
	c := r.calls[0]
	if c.count != 3 || c.timeout != time.Second || c.interval != protocol.PingInterval {
		t.Fatalf("%+v", c)
	}
}

func TestPingBounds(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1", Count: 0}); err != nil || r.calls[0].count != 1 {
		t.Fatalf("count 0: err=%v calls=%+v", err, r.calls)
	}
	n := r.echoCalls()
	for _, c := range []struct {
		name string
		req  protocol.PingRequest
		want string
	}{
		{"count 6", protocol.PingRequest{Host: "127.0.0.1", Count: 6}, "count must be 1 to 5"},
		{"count -1", protocol.PingRequest{Host: "127.0.0.1", Count: -1}, "count must be 1 to 5"},
		{"timeout 50ms", protocol.PingRequest{Host: "127.0.0.1", TimeoutMS: 50}, "timeout_ms must be 100 to 5000"},
		{"timeout 6s", protocol.PingRequest{Host: "127.0.0.1", TimeoutMS: 6000}, "timeout_ms must be 100 to 5000"},
		{"5 x 3s", protocol.PingRequest{Host: "127.0.0.1", Count: 5, TimeoutMS: 3000}, "count x timeout_ms must be at most 10000"},
		{"network", protocol.PingRequest{Host: "127.0.0.1", Network: "tcp"}, "network must be"},
		{"empty host", protocol.PingRequest{}, "host is required"},
		{"long host", protocol.PingRequest{Host: strings.Repeat("a", 300)}, "host is too long"},
	} {
		if _, err := r.h.Ping("probe", c.req); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	if r.echoCalls() != n {
		t.Fatal("echo called for a refused request")
	}
}

func TestPingRefusesBadTargets(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.dns = func(context.Context, string, string) ([]net.IP, error) { return []net.IP{net.ParseIP("0.0.0.0")}, nil }
	for _, h := range []string{"224.0.0.1", "ff02::1", "0.0.0.0", "255.255.255.255", "unspecified.example"} {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: h}); err == nil {
			t.Errorf("%s pinged", h)
		}
	}
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "::1", Network: "ip4"}); err == nil {
		t.Error("ip6 literal accepted for network ip4")
	}
	if r.echoCalls() != 0 {
		t.Fatalf("echo called %d times", r.echoCalls())
	}
}

func TestPingRateLimit(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.enable(t, "other", "^1.2", manifest.PermNetICMP)
	for i := 0; i < protocol.PingEchoesPerMinute/protocol.MaxPingCount; i++ {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1", Count: protocol.MaxPingCount}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		r.mu.Lock()
		r.now = r.now.Add(100 * time.Millisecond)
		r.mu.Unlock()
	}
	n := r.echoCalls()
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"}); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("err = %v", err)
	}
	if r.echoCalls() != n {
		t.Fatal("echo called while rate limited")
	}
	if _, err := r.h.Ping("other", protocol.PingRequest{Host: "127.0.0.1"}); err != nil {
		t.Fatalf("second plugin: %v", err)
	}
	r.mu.Lock()
	r.now = r.now.Add(61 * time.Second)
	r.mu.Unlock()
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"}); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestPingInflightCap(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.enable(t, "other", "^1.2", manifest.PermNetICMP)
	r.gate, r.enter = make(chan struct{}), make(chan struct{}, protocol.MaxPingInflight)
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxPingInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"}); err != nil {
				t.Error(err)
			}
		}()
	}
	for i := 0; i < protocol.MaxPingInflight; i++ {
		<-r.enter
	}
	_, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"})
	if err == nil || !strings.Contains(err.Error(), "too many pings in flight") {
		t.Fatalf("ninth call: %v", err)
	}
	if r.echoCalls() != protocol.MaxPingInflight {
		t.Fatalf("echo calls = %d", r.echoCalls())
	}
	close(r.gate)
	wg.Wait()
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "127.0.0.1"}); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestPingResolvesNameWithTimeout(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	exited := make(chan struct{})
	r.dns = func(ctx context.Context, _, _ string) ([]net.IP, error) {
		defer close(exited)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	before := runtime.NumGoroutine()
	errc := make(chan error, 1)
	go func() { _, err := r.h.Ping("probe", protocol.PingRequest{Host: "slow.example"}); errc <- err }()
	select {
	case err := <-errc:
		t.Fatalf("returned before the timeout: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	r.timer <- time.Time{}
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "resolving") {
		t.Fatalf("err = %v", err)
	}
	<-exited
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
	if r.echoCalls() != 0 {
		t.Fatal("echo called")
	}
}

func TestPingNetworkSelectsFamily(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.dns = func(_ context.Context, _, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.0.2.1"), net.ParseIP("2001:db8::1")}, nil
	}
	for network, want := range map[string]string{"ip6": "2001:db8::1", "ip4": "192.0.2.1", "": "192.0.2.1"} {
		resp, err := r.h.Ping("probe", protocol.PingRequest{Host: "dual.example", Network: network})
		if err != nil || resp.Addr != want {
			t.Fatalf("network %q: %+v %v", network, resp, err)
		}
	}
	r.dns = func(_ context.Context, _, _ string) ([]net.IP, error) { return []net.IP{net.ParseIP("192.0.2.1")}, nil }
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "v4only.example", Network: "ip6"}); err == nil {
		t.Fatal("no ip6 address, but pinged")
	}
}

func TestPingLookupBudgetIsSeparate(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.enable(t, "other", "^1.2", manifest.PermNetICMP)
	r.dns = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.0.2.1")}, nil
	}
	for i := 0; i < protocol.PingLookupsPerMinute; i++ {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "a.example"}); err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
	}
	n := r.echoCalls()
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "a.example"}); err == nil || !strings.Contains(err.Error(), "lookups") || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("61st lookup: %v", err)
	}
	if r.echoCalls() != n {
		t.Fatal("echo called for a refused lookup")
	}
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "192.0.2.1", Count: 5}); err != nil {
		t.Fatalf("literal after the lookup budget is spent: %v", err)
	}
	if _, err := r.h.Ping("other", protocol.PingRequest{Host: "a.example"}); err != nil {
		t.Fatalf("second plugin: %v", err)
	}
	r.mu.Lock()
	r.now = r.now.Add(61 * time.Second)
	r.mu.Unlock()
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "a.example"}); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestPingLookupsDoNotSpendEchoBudgetOnLiterals(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	for i := 0; i < protocol.PingEchoesPerMinute/protocol.MaxPingCount; i++ {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "192.0.2.1", Count: protocol.MaxPingCount}); err != nil {
			t.Fatal(err)
		}
	}
	r.dns = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.0.2.1")}, nil
	}
	if _, err := r.h.Ping("probe", protocol.PingRequest{Host: "a.example"}); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("echo budget not enforced for names: %v", err)
	}
}

func TestPingHostCharset(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	r.dns = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.0.2.1")}, nil
	}
	for _, h := range []string{"a/b", "fe80::1%eth0", "a b", "a@b", "[::1]", "a*b", "a\\b", "a?b", "hé.example", "a,b", "a;b", "a=b"} {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: h}); err == nil || !strings.Contains(err.Error(), "host may contain only") {
			t.Errorf("%q: err = %v", h, err)
		}
	}
	for _, h := range []string{"a-b.example", "A_b.example.", "2001:db8::1", "10.0.0.1"} {
		if _, err := r.h.Ping("probe", protocol.PingRequest{Host: h}); err != nil && strings.Contains(err.Error(), "host may contain only") {
			t.Errorf("%q refused: %v", h, err)
		}
	}
}

func TestPingResolverErrorsAreMapped(t *testing.T) {
	r := newPingRig(t)
	r.enable(t, "probe", "^1.2", manifest.PermNetICMP)
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"not found": {&net.DNSError{Err: "no such host", Name: "x.example", Server: "10.9.8.7:53", IsNotFound: true}, "no such host"},
		"timeout":   {&net.DNSError{Err: "i/o timeout", Name: "x.example", Server: "10.9.8.7:53", IsTimeout: true}, "timeout"},
		"other":     {&net.DNSError{Err: "server misbehaving", Name: "x.example", Server: "10.9.8.7:53"}, "lookup failed"},
		"plain":     {errors.New("dial udp 10.9.8.7:53: connect: refused"), "lookup failed"},
		"deadline":  {context.DeadlineExceeded, "timeout"},
	} {
		r.dns = func(context.Context, string, string) ([]net.IP, error) { return nil, c.err }
		_, err := r.h.Ping("probe", protocol.PingRequest{Host: "x.example"})
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "10.9.8.7") || strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "misbehaving") {
			t.Errorf("%s: err = %v, want %q and no resolver text", name, err, c.want)
		}
	}
}
