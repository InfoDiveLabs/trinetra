package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const callContract = `{"capability":"checks@1","minor":%d,"title":"Checks",
 "series":[{"pattern":"check.<name>.up"}],
 "services":[
  {"method":"list","request":{"type":"object","properties":{"q":{"type":"string","maxLength":64}},"required":["q"]},
   "response":{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}},
  {"method":"scan","requires_permissions":["net.outbound"],"request":{"type":"object"},"response":{"type":"object"}}%s]}`

func callContractAt(t *testing.T, minor int) capability.Contract {
	t.Helper()
	extra := ""
	if minor >= 2 {
		extra = `,{"method":"newlist","since":2,"request":{"type":"object"},"response":{"type":"object"}}`
	}
	c, err := capability.ParseContract([]byte(fmt.Sprintf(callContract, minor, extra)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type fakeCatalog struct{ by map[int]capability.Contract }

func (f fakeCatalog) Contract(key string, minor int) (capability.Contract, string, bool) {
	c, ok := f.by[minor]
	return c, "", ok
}
func (fakeCatalog) DefaultProvider(string) (string, bool, bool) { return "", false, false }
func (fakeCatalog) Providers(string) []string                   { return nil }

type serveCall struct {
	provider string
	req      protocol.ServeRequest
}

type callRig struct {
	*capRig
	mu    sync.Mutex
	calls []serveCall
	serve func(ctx context.Context, provider string, req protocol.ServeRequest) (json.RawMessage, error)
	now   time.Time
	tt    *testing.T
}

func newCallRig(t *testing.T) *callRig {
	t.Helper()
	r := &callRig{capRig: newCapRig(t), now: time.Unix(1_800_000_000, 0), tt: t}
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return json.RawMessage(`{"n":3}`), nil
	}
	r.h.d.Now = func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	}
	r.h.d.Serve = func(ctx context.Context, provider string, req protocol.ServeRequest) (json.RawMessage, error) {
		r.mu.Lock()
		r.calls = append(r.calls, serveCall{provider, req})
		f := r.serve
		r.mu.Unlock()
		return f(ctx, provider, req)
	}
	r.enable(t, "checker")
	r.consumer(t, "cons", "^1.2")
	r.bindOfficial("cons", "checker")
	return r
}

func (r *callRig) bindOfficial(consumer, provider string) {
	r.bind(consumer, capability.Bound{Provider: provider, Contract: callContractAt(r.tt, 0), Official: true})
}

func (r *callRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *callRig) nCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *callRig) call(consumer, method, body string) (protocol.CapCallResponse, error) {
	return r.h.CallCapability(context.Background(), consumer, protocol.CapCallRequest{Capability: "checks@1", Method: method, Request: json.RawMessage(body)})
}

func TestCallRoundTrip(t *testing.T) {
	r := newCallRig(t)
	resp, err := r.call("cons", "list", `{"q":"web"}`)
	if err != nil || string(resp.Response) != `{"n":3}` {
		t.Fatalf("%s %v", resp.Response, err)
	}
	if len(r.calls) != 1 || r.calls[0].provider != "checker" {
		t.Fatalf("%+v", r.calls)
	}
	got := r.calls[0].req
	if got.CallerID != "cons" || got.Capability != "checks@1" || got.Method != "list" || string(got.Request) != `{"q":"web"}` {
		t.Fatalf("%+v", got)
	}
}

func TestCallProviderNotRunningFailsFast(t *testing.T) {
	r := newCallRig(t)
	r.enableNoHello(t, "sleeper")
	r.bindOfficial("cons", "sleeper")
	start := time.Now()
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "provider sleeper is not running") || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if r.nCalls() != 0 {
		t.Fatal("provider dialled")
	}
}

func TestCallBadResponseIsProviderError(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return json.RawMessage(`{"n":"x","leak":"TOPSECRET"}`), nil
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrProvider) || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatalf("%v", err)
	}
	if e, _ := r.h.ServeStats("checker"); e != 1 {
		t.Fatalf("ServeErrors %d", e)
	}
}

func TestCallOversizeResponseIsProviderError(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return json.RawMessage(`{"n":1,"pad":"` + strings.Repeat("A", protocol.MaxCapPayload) + `"}`), nil
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrProvider) {
		t.Fatalf("%v", err)
	}
	if e, _ := r.h.ServeStats("checker"); e != 1 {
		t.Fatalf("ServeErrors %d", e)
	}
}

func TestCallOversizeRequest(t *testing.T) {
	r := newCallRig(t)
	_, err := r.call("cons", "list", `{"q":"x","pad":"`+strings.Repeat("A", protocol.MaxCapPayload)+`"}`)
	if !errors.Is(err, protocol.ErrTooLarge) || r.nCalls() != 0 {
		t.Fatalf("%v", err)
	}
}

func TestCallRequestSchemaRejected(t *testing.T) {
	r := newCallRig(t)
	for _, body := range []string{`{"q":5}`, `{}`, ``, `[]`, `{"q":"a","q":"b"}`, `{"q":"` + strings.Repeat("a", 65) + `"}`} {
		if _, err := r.call("cons", "list", body); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
	if r.nCalls() != 0 {
		t.Fatal("provider dialled")
	}
}

func TestCallRateLimit(t *testing.T) {
	r := newCallRig(t)
	for i := 0; i < protocol.CapCallsPerMinute; i++ {
		if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("121st: %v", err)
	}
	if _, rej := r.h.ServeStats("checker"); rej != 1 {
		t.Fatalf("ServeRejected %d", rej)
	}
	r.advance(time.Minute)
	if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
		t.Fatalf("after a minute: %v", err)
	}
}

func TestCallInFlightCap(t *testing.T) {
	r := newCallRig(t)
	release := make(chan struct{})
	var started atomic.Int32
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		started.Add(1)
		<-release
		return json.RawMessage(`{"n":1}`), nil
	}
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxCapInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
				t.Error(err)
			}
		}()
	}
	for started.Load() < protocol.MaxCapInflight {
		time.Sleep(time.Millisecond)
	}
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("5th: %v", err)
	}
	close(release)
	wg.Wait()
	if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestCallLimitsArePerPair(t *testing.T) {
	r := newCallRig(t)
	r.consumer(t, "cons2", "^1.2")
	r.bindOfficial("cons2", "checker")
	for i := 0; i < protocol.CapCallsPerMinute; i++ {
		if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	if _, err := r.call("cons2", "list", `{"q":"x"}`); err != nil {
		t.Fatalf("another consumer: %v", err)
	}
}

func TestCapSeriesSharesCallBucket(t *testing.T) {
	r := newCallRig(t)
	r.publish("checker", "check.web.up")
	for i := 0; i < protocol.CapCallsPerMinute; i++ {
		if _, err := r.get("cons", "check.<name>.up"); err != nil {
			t.Fatalf("series %d: %v", i+1, err)
		}
	}
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("call after series burst: %v", err)
	}
	r.advance(time.Minute)
	for i := 0; i < protocol.CapCallsPerMinute; i++ {
		if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if _, err := r.get("cons", "check.<name>.up"); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("series after call burst: %v", err)
	}
}

func TestCallTimeoutIsDeadline(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, fmt.Errorf("%w: checker.Plugin.Serve after 10s", protocol.ErrDeadline)
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrDeadline) || strings.Contains(err.Error(), "checker") {
		t.Fatalf("%v", err)
	}
	if e, _ := r.h.ServeStats("checker"); e != 1 {
		t.Fatalf("ServeErrors %d", e)
	}
}

func TestCallFullProviderPoolIsRateLimited(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, fmt.Errorf("%w: checker", protocol.ErrBusy)
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	if _, rej := r.h.ServeStats("checker"); rej != 1 {
		t.Fatalf("ServeRejected %d", rej)
	}
}

func TestCallerIDSetByHost(t *testing.T) {
	r := newCallRig(t)
	if _, err := r.call("cons", "list", `{"q":"x","caller_id":"admin","CallerID":"admin"}`); err != nil {
		t.Fatal(err)
	}
	if got := r.calls[0].req.CallerID; got != "cons" {
		t.Fatalf("caller id %q", got)
	}
}

func TestCallMethodPermissionRequired(t *testing.T) {
	r := newCallRig(t)
	if _, err := r.call("cons", "scan", `{}`); !errors.Is(err, protocol.ErrPermissionDenied) || r.nCalls() != 0 {
		t.Fatalf("%v", err)
	}
	r.consumer(t, "net", "^1.2", manifest.PermNetOutbound)
	r.bindOfficial("net", "checker")
	if _, err := r.call("net", "scan", `{}`); err != nil {
		t.Fatalf("%v", err)
	}
	if r.nCalls() != 1 {
		t.Fatal("not relayed")
	}
}

func TestCallUnknownMethod(t *testing.T) {
	r := newCallRig(t)
	_, err := r.call("cons", "nope", `{}`)
	if err == nil || errors.Is(err, protocol.ErrProvider) || r.nCalls() != 0 {
		t.Fatalf("%v", err)
	}
}

func TestCallOlderProviderMinor(t *testing.T) {
	r := newCallRig(t)
	r.h.d.Catalog = func() capability.Catalog {
		return fakeCatalog{by: map[int]capability.Contract{0: callContractAt(t, 0), 2: callContractAt(t, 2)}}
	}
	_, err := r.call("cons", "newlist", `{}`)
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "provider implements checks@1.0, method needs 1.2") {
		t.Fatalf("%v", err)
	}
	if r.nCalls() != 0 {
		t.Fatal("provider dialled")
	}
}

func TestCallRefusedBeforeCapabilityBound(t *testing.T) {
	r := newCallRig(t)
	r.consumer(t, "loner", "^1.2")
	if _, err := r.call("loner", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	r.consumer(t, "old", "^1.1")
	r.bindOfficial("old", "checker")
	if _, err := r.call("old", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("host_api 1.1: %v", err)
	}
}

func TestCallErrorsHideUnofficialProviderID(t *testing.T) {
	r := newCallRig(t)
	r.enable(t, "hush-prov")
	r.consumer(t, "c3", "^1.2")
	r.caps.bound["c3|checks@1"] = capability.Bound{Provider: "hush-prov", Contract: callContractAt(t, 0), Official: false}
	for name, fn := range map[string]func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error){
		"deadline": func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return nil, fmt.Errorf("%w: hush-prov", protocol.ErrDeadline)
		},
		"transport": func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return nil, errors.New("read unix hush-prov: broken pipe")
		},
		"busy": func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return nil, fmt.Errorf("%w: hush-prov", protocol.ErrBusy)
		},
		"gone": func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return nil, fmt.Errorf("%w: hush-prov", protocol.ErrNotRunning)
		},
		"bad": func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return json.RawMessage(`{"n":"hush-prov"}`), nil
		},
	} {
		r.serve = fn
		_, err := r.call("c3", "list", `{"q":"x"}`)
		if err == nil || strings.Contains(err.Error(), "hush-prov") {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.enableNoHello(t, "idle-prov")
	r.caps.bound["c3|checks@1"] = capability.Bound{Provider: "idle-prov", Contract: callContractAt(t, 0), Official: false}
	if _, err := r.call("c3", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrUnavailable) || strings.Contains(err.Error(), "idle-prov") {
		t.Fatalf("%v", err)
	}
}

func TestCallProviderErrorIsProviderError(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, &remoteError{msg: "disk exploded"}
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrProvider) || !strings.Contains(err.Error(), "disk exploded") {
		t.Fatalf("%v", err)
	}
}

func TestProviderErrorTruncated512(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, &remoteError{msg: strings.Repeat("é", 2000)}
	}
	_, err := r.call("cons", "list", `{"q":"x"}`)
	if !errors.Is(err, protocol.ErrProvider) {
		t.Fatal(err)
	}
	msg := strings.TrimPrefix(err.Error(), protocol.ErrProvider.Error()+": ")
	if len(msg) == 0 || len(msg) > protocol.MaxProviderError || !strings.HasPrefix(msg, "é") {
		t.Fatalf("%d bytes", len(msg))
	}
}

func TestCallThroughRealCaller(t *testing.T) {
	r := newCallRig(t)
	fp := startFakePlugin(t, r.inv, "checker")
	c := NewCaller(func() plugin.Inventory { return r.inv })
	c.helloed = r.reg.Helloed
	r.h.d.Serve = c.Serve
	var got protocol.ServeRequest
	fp.handler = func(req protocol.Request) (any, string) {
		if req.Method != protocol.CallServe {
			return nil, "wrong method " + req.Method
		}
		_ = json.Unmarshal(req.Params, &got)
		return protocol.ServeResponse{Response: json.RawMessage(`{"n":9}`)}, ""
	}
	resp, err := r.call("cons", "list", `{"q":"web"}`)
	if err != nil || string(resp.Response) != `{"n":9}` || got.CallerID != "cons" || got.Method != "list" {
		t.Fatalf("%s %v %+v", resp.Response, err, got)
	}
	fp.handler = func(protocol.Request) (any, string) { return nil, strings.Repeat("x", 3000) }
	_, err = r.call("cons", "list", `{"q":"web"}`)
	if !errors.Is(err, protocol.ErrProvider) || len(err.Error()) > protocol.MaxProviderError+len(protocol.ErrProvider.Error())+4 {
		t.Fatalf("%d %v", len(err.Error()), errors.Is(err, protocol.ErrProvider))
	}
	fp.bigReply = true
	if _, err = r.call("cons", "list", `{"q":"web"}`); !errors.Is(err, protocol.ErrProvider) {
		t.Fatalf("%v", err)
	}
}

func TestServeTimeout(t *testing.T) {
	c, inv, fp := callerRig(t)
	inv.add(enabledPlugin("probe"))
	c.capTimeout = 150 * time.Millisecond
	fp.handler = func(protocol.Request) (any, string) { <-fp.hold; return nil, "" }
	_, err := c.Serve(context.Background(), "probe", protocol.ServeRequest{Capability: "checks@1", Method: "list", Request: json.RawMessage(`{}`)})
	if !errors.Is(err, protocol.ErrDeadline) {
		t.Fatalf("%v", err)
	}
	if protocol.CapCallTimeout != 10*time.Second {
		t.Fatal("CapCallTimeout")
	}
}

func TestServePoolSeparateFromDeliver(t *testing.T) {
	c, inv, fp := callerRig(t)
	inv.add(enabledPlugin("probe", manifest.PermAlertsDeliver))
	fp.handler = func(req protocol.Request) (any, string) {
		if req.Method == protocol.CallServe {
			<-fp.hold
		}
		return map[string]any{}, ""
	}
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxServeInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.Serve(context.Background(), "probe", protocol.ServeRequest{Capability: "checks@1", Method: "list", Request: json.RawMessage(`{}`)})
		}()
	}
	for fp.calls.Load() < protocol.MaxServeInflight {
		time.Sleep(time.Millisecond)
	}
	if _, err := c.Serve(context.Background(), "probe", protocol.ServeRequest{Capability: "checks@1", Method: "list", Request: json.RawMessage(`{}`)}); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("serve over the pool: %v", err)
	}
	if err := c.Deliver(context.Background(), "probe", protocol.DeliverRequest{Kind: "teams"}); err != nil {
		t.Fatalf("deliver while serves are blocked: %v", err)
	}
	close(fp.hold)
	wg.Wait()
}

func TestServeNeedsHello(t *testing.T) {
	c, inv, _ := callerRig(t)
	inv.add(enabledPlugin("probe"))
	c.helloed = func(string) bool { return false }
	_, err := c.Serve(context.Background(), "probe", protocol.ServeRequest{Capability: "checks@1", Method: "list", Request: json.RawMessage(`{}`)})
	if !errors.Is(err, protocol.ErrNotRunning) {
		t.Fatalf("%v", err)
	}
}

func TestServeStatsForgotten(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	_, _ = r.call("cons", "list", `{"q":"x"}`)
	r.h.ForgetCalls("checker")
	if e, rej := r.h.ServeStats("checker"); e != 0 || rej != 0 {
		t.Fatal("stats kept")
	}
	r.h.capCalls.mu.Lock()
	n := len(r.h.capCalls.pairs)
	r.h.capCalls.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d pairs kept", n)
	}
}

func TestServiceHealthCountsServeFailures(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, &remoteError{msg: "x"}
	}
	_, _ = r.call("cons", "list", `{"q":"x"}`)
	s := &Service{Host: r.h, Series: r.h.d.Series, Logs: r.h.d.Logs, Caller: NewCaller(nil)}
	if h := s.Health("checker"); h.ServeErrors != 1 || h.ServeRejected != 0 {
		t.Fatalf("%+v", h)
	}
}

type countingCaps struct {
	capability.Resolver
	n atomic.Int32
}

func (c *countingCaps) Resolve(consumer, ref string) (capability.Bound, error) {
	c.n.Add(1)
	return c.Resolver.Resolve(consumer, ref)
}

type countingCatalog struct {
	fakeCatalog
	n atomic.Int32
}

func (c *countingCatalog) Contract(key string, minor int) (capability.Contract, string, bool) {
	c.n.Add(1)
	return c.fakeCatalog.Contract(key, minor)
}

func TestRefusedCallDoesNoContractRead(t *testing.T) {
	r := newCallRig(t)
	cc := &countingCaps{Resolver: r.caps}
	r.h.d.Caps = cc
	cat := &countingCatalog{fakeCatalog: fakeCatalog{by: map[int]capability.Contract{2: callContractAt(t, 2)}}}
	r.h.d.Catalog = func() capability.Catalog { return cat }
	for i := 0; i < protocol.CapCallsPerMinute; i++ {
		if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
			t.Fatal(err)
		}
	}
	resolves := cc.n.Load()
	for _, m := range []string{"list", "newlist", "nope"} {
		if _, err := r.call("cons", m, `{"q":"x"}`); !errors.Is(err, protocol.ErrRateLimited) {
			t.Fatalf("%s: %v", m, err)
		}
	}
	if _, err := r.get("cons", "check.<name>.up"); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatal(err)
	}
	if cc.n.Load() != resolves || cat.n.Load() != 0 {
		t.Fatalf("resolves %d -> %d, catalog reads %d", resolves, cc.n.Load(), cat.n.Load())
	}
	if _, rej := r.h.ServeStats("checker"); rej != 4 {
		t.Fatalf("ServeRejected %d", rej)
	}
}

func TestLimitKeyedByRequiredCapabilityOnly(t *testing.T) {
	r := newCallRig(t)
	p, _ := r.inv.Get("cons")
	p.Manifest.Requires = []manifest.Requirement{{Capability: "checks@1"}}
	r.inv.add(p)
	for i := 0; i < 1000; i++ {
		_, _ = r.h.CallCapability(context.Background(), "cons", protocol.CapCallRequest{Capability: fmt.Sprintf("junk@%d", i+2), Method: "list", Request: json.RawMessage(`{}`)})
	}
	r.h.capCalls.mu.Lock()
	n := len(r.h.capCalls.pairs)
	r.h.capCalls.mu.Unlock()
	if n > 1 {
		t.Fatalf("%d buckets from capabilities the consumer does not require", n)
	}
}

func TestForgetCallsKeepsInflightCounts(t *testing.T) {
	r := newCallRig(t)
	release := make(chan struct{})
	var started atomic.Int32
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		started.Add(1)
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		return json.RawMessage(`{"n":1}`), nil
	}
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxCapInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.call("cons", "list", `{"q":"x"}`)
		}()
	}
	for started.Load() < protocol.MaxCapInflight {
		time.Sleep(time.Millisecond)
	}
	r.h.ForgetCalls("checker")
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("forget freed in-flight slots: %v", err)
	}
	r.h.ForgetCalls("checker")
	close(release)
	wg.Wait()
	r.h.capCalls.mu.Lock()
	n := len(r.h.capCalls.pairs) + len(r.h.capCalls.slots)
	r.h.capCalls.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d buckets kept after drain", n)
	}
}

func TestProviderDeadlineTextIsDeadline(t *testing.T) {
	r := newCallRig(t)
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		return nil, &remoteError{msg: protocol.ErrDeadline.Error() + ": handler exceeded 9.5s"}
	}
	if _, err := r.call("cons", "list", `{"q":"x"}`); !errors.Is(err, protocol.ErrDeadline) {
		t.Fatalf("%v", err)
	}
}

func TestInflightCapCoversAllCapabilitiesOfOneProvider(t *testing.T) {
	r := newCallRig(t)
	p, _ := r.inv.Get("cons")
	p.Manifest.Requires = append(p.Manifest.Requires, manifest.Requirement{Capability: "other@1"})
	r.inv.add(p)
	oc := callContractAt(t, 0)
	oc.Capability = "other@1"
	r.caps.bound["cons|other@1"] = capability.Bound{Provider: "checker", Contract: oc, Official: true}
	release := make(chan struct{})
	var started atomic.Int32
	r.serve = func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
		started.Add(1)
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		return json.RawMessage(`{"n":1}`), nil
	}
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxCapInflight; i++ {
		ref := "checks@1"
		if i%2 == 1 {
			ref = "other@1"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.h.CallCapability(context.Background(), "cons", protocol.CapCallRequest{Capability: ref, Method: "list", Request: json.RawMessage(`{"q":"x"}`)})
		}()
	}
	for started.Load() < protocol.MaxCapInflight {
		time.Sleep(time.Millisecond)
	}
	for _, ref := range []string{"checks@1", "other@1"} {
		_, err := r.h.CallCapability(context.Background(), "cons", protocol.CapCallRequest{Capability: ref, Method: "list", Request: json.RawMessage(`{"q":"x"}`)})
		if !errors.Is(err, protocol.ErrBusy) {
			t.Fatalf("%s over the provider total: %v", ref, err)
		}
	}
	close(release)
	wg.Wait()
	if _, err := r.call("cons", "list", `{"q":"x"}`); err != nil {
		t.Fatalf("after drain: %v", err)
	}
}
