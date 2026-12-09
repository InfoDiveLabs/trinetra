package pluginsdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func startPlugin(t *testing.T, perms ...manifest.Permission) (*pluginsdktest.FakeHost, *pluginsdk.Plugin) {
	t.Helper()
	h := pluginsdktest.New(t, "probe", perms, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	return h, p
}

func TestSDKCallRoundTrip(t *testing.T) {
	h, p := startPlugin(t)
	h.SetCapReply("checks@1", "list", map[string]any{"n": 3}, nil)
	var out struct{ N int }
	if err := p.Call(context.Background(), "checks@1", "list", map[string]any{"q": "x"}, &out); err != nil || out.N != 3 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestSDKCallErrorsAreSentinels(t *testing.T) {
	h, p := startPlugin(t)
	h.SetCapReply("checks@1", "list", nil, errors.New(protocol.ErrProvider.Error()+": boom"))
	err := p.Call(context.Background(), "checks@1", "list", struct{}{}, nil)
	if !errors.Is(err, pluginsdk.ErrProvider) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("%v", err)
	}
	h.SetCapReply("checks@1", "list", nil, errors.New(protocol.ErrRateLimited.Error()+": slow down"))
	if err := p.Call(context.Background(), "checks@1", "list", struct{}{}, nil); !errors.Is(err, pluginsdk.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
}

func TestSDKCallHonoursContext(t *testing.T) {
	h, p := startPlugin(t)
	gate := make(chan struct{})
	defer close(gate)
	h.SetCapGate(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := p.Call(ctx, "checks@1", "list", struct{}{}, nil); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestSDKCallDoesNotBlockPublish(t *testing.T) {
	h, p := startPlugin(t, manifest.PermMetricsPublish)
	gate := make(chan struct{})
	h.SetCapGate(gate)
	h.SetCapReply("checks@1", "list", map[string]any{}, nil)
	done := make(chan error, 1)
	go func() { done <- p.Call(context.Background(), "checks@1", "list", struct{}{}, nil) }()
	time.Sleep(100 * time.Millisecond)
	pub := make(chan error, 1)
	go func() { _, err := p.Publish(0, map[string]float64{"a": 1}); pub <- err }()
	select {
	case err := <-pub:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked behind a pending Call")
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSDKServeDispatchesWithCallerID(t *testing.T) {
	h, p := startPlugin(t)
	p.Serve("checks@1", "list", func(ctx context.Context, caller string, req json.RawMessage) (any, error) {
		return map[string]any{"caller": caller, "req": json.RawMessage(req)}, nil
	})
	raw, err := h.CallServe("checks@1", "list", "cons", map[string]any{"q": "x", "caller_id": "evil"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Caller string
		Req    map[string]string
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Caller != "cons" || got.Req["caller_id"] != "evil" {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestServeUnknownMethodNotServed(t *testing.T) {
	h, p := startPlugin(t)
	p.Serve("checks@1", "list", func(context.Context, string, json.RawMessage) (any, error) { return struct{}{}, nil })
	for _, m := range [][2]string{{"checks@1", "nope"}, {"other@1", "list"}} {
		if _, err := h.CallServe(m[0], m[1], "cons", struct{}{}); err == nil || !strings.Contains(err.Error(), "method not served") {
			t.Fatalf("%v: %v", m, err)
		}
	}
}

func TestServeHandlerErrorAndPanic(t *testing.T) {
	h, p := startPlugin(t)
	p.Serve("checks@1", "fail", func(context.Context, string, json.RawMessage) (any, error) { return nil, errors.New("disk on fire") })
	p.Serve("checks@1", "boom", func(context.Context, string, json.RawMessage) (any, error) { panic("oops") })
	if _, err := h.CallServe("checks@1", "fail", "c", struct{}{}); err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Fatalf("%v", err)
	}
	if _, err := h.CallServe("checks@1", "boom", "c", struct{}{}); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("%v", err)
	}
	if _, err := h.CallServe("checks@1", "fail", "c", struct{}{}); err == nil {
		t.Fatal("plugin stopped serving after a panic")
	}
}

func TestServeHandlerTimeoutIsDeadline(t *testing.T) {
	if want := protocol.CapCallTimeout - 500*time.Millisecond; pluginsdk.ServeTimeout() != want {
		t.Fatalf("serve timeout %v, want %v", pluginsdk.ServeTimeout(), want)
	}
	defer pluginsdk.SetServeTimeout(100 * time.Millisecond)()
	h, p := startPlugin(t)
	p.Serve("checks@1", "slow", func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	_, err := h.CallServe("checks@1", "slow", "c", struct{}{})
	if err == nil || !strings.HasPrefix(err.Error(), protocol.ErrDeadline.Error()) {
		t.Fatalf("%v", err)
	}
}
