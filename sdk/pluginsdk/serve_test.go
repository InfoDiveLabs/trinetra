package pluginsdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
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

func waitReports(t *testing.T, h *pluginsdktest.FakeHost, n int) []protocol.ErrorReport {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if r := h.ErrorReports(); len(r) >= n {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %d error reports, want %d", len(h.ErrorReports()), n)
	return nil
}

func boomHandler(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) { panic("boom") }

func TestHandlerPanicIsReported(t *testing.T) {
	h, p := startPlugin(t)
	p.HandleSlot("bad", boomHandler)
	if _, err := h.Render("bad", protocol.SlotContext{}); err == nil || err.Error() != "plugin handler panic: boom" {
		t.Fatalf("%v", err)
	}
	r := waitReports(t, h, 1)
	if len(r) != 1 {
		t.Fatalf("%d reports", len(r))
	}
	const fn = "github.com/InfoDiveLabs/trinetra/sdk/pluginsdk_test.boomHandler"
	if r[0].Message != "panic: boom" || !strings.Contains(r[0].Stack, fn) || r[0].Frame != fn ||
		len(r[0].Fields) != 1 || r[0].Fields["call"] != "RenderSlot" {
		t.Fatalf("%+v", r[0])
	}
}

func TestPanicReportRefusedByOldHost(t *testing.T) {
	h, p := startPlugin(t)
	h.RefuseMethod(protocol.MethodReportError)
	p.HandleSlot("bad", boomHandler)
	p.HandleSlot("good", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Text("t", "ok")}, nil
	})
	start := time.Now()
	if _, err := h.Render("bad", protocol.SlotContext{}); err == nil || err.Error() != "plugin handler panic: boom" {
		t.Fatalf("%v", err)
	}
	out, err := h.Render("good", protocol.SlotContext{})
	if err != nil || len(out.Widgets) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	time.Sleep(100 * time.Millisecond)
	if r := h.ErrorReports(); len(r) != 0 {
		t.Fatalf("refused method recorded %+v", r)
	}
}

func TestReportErrorSendsMessageAndFields(t *testing.T) {
	h, p := startPlugin(t)
	p.ReportError(errors.New("disk on fire"), map[string]string{"disk": "sda"})
	r := waitReports(t, h, 1)
	if r[0].Message != "disk on fire" || r[0].Fields["disk"] != "sda" || len(r[0].Fields) != 1 || r[0].Stack != "" {
		t.Fatalf("%+v", r[0])
	}
}

func TestReportErrorCopiesFields(t *testing.T) {
	h, p := startPlugin(t)
	f := map[string]string{}
	for i := range 20 {
		f["i"] = fmt.Sprint(i)
		p.ReportError(errors.New("x"), f)
		f["i"] = "changed"
		waitReports(t, h, i+1)
	}
	r := waitReports(t, h, 20)
	seen := map[string]bool{}
	for _, x := range r {
		seen[x.Fields["i"]] = true
	}
	if seen["changed"] || len(seen) != 20 {
		t.Fatalf("%v", seen)
	}
}

func TestErrorsNeedsPermission(t *testing.T) {
	h, p := startPlugin(t)
	h.SetJournalErrors(protocol.ErrorsResponse{Groups: []protocol.ErrorGroup{{ErrID: "e1"}}}, map[string]protocol.ErrorDetail{"e1": {}})
	if _, err := p.JournalErrors(protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("Errors: %v", err)
	}
	if _, err := p.JournalError("e1"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("Error: %v", err)
	}
}

func TestErrorsAndErrorRoundTrip(t *testing.T) {
	h, p := startPlugin(t, manifest.PermErrorsRead)
	groups := make([]protocol.ErrorGroup, protocol.MaxErrorGroups+5)
	for i := range groups {
		groups[i] = protocol.ErrorGroup{ErrID: fmt.Sprintf("%012x", i), Component: "daemon", Count: 1}
	}
	env := protocol.ErrorEnv{Version: "0.8.0", OS: "linux", Arch: "amd64", Isolation: "namespace"}
	det := protocol.ErrorDetail{ErrorGroup: groups[0], Stack: "goroutine 1", Occurrences: []protocol.ErrorOccurrence{{Time: 5, Host: "h", Count: 1}}}
	h.SetJournalErrors(protocol.ErrorsResponse{Groups: groups, Env: env}, map[string]protocol.ErrorDetail{"000000000000": det})
	got, err := p.JournalErrors(protocol.ErrorsQuery{Limit: 3})
	if err != nil || len(got.Groups) != 3 || !got.Truncated || got.Env != env || got.Groups[0].ErrID != "000000000000" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = p.JournalErrors(protocol.ErrorsQuery{Limit: 1000})
	if err != nil || len(got.Groups) != protocol.MaxErrorGroups || !got.Truncated {
		t.Fatalf("%d %v %v", len(got.Groups), got.Truncated, err)
	}
	d, err := p.JournalError("000000000000")
	if err != nil || d.Stack != "goroutine 1" || d.ErrID != "000000000000" || len(d.Occurrences) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestErrorUnknownID(t *testing.T) {
	h, p := startPlugin(t, manifest.PermErrorsRead)
	h.SetJournalErrors(protocol.ErrorsResponse{}, nil)
	if _, err := p.JournalError("0123456789ab"); err == nil || err.Error() != "no error with id 0123456789ab" {
		t.Fatalf("%v", err)
	}
	for _, id := range []string{"", "nope", "../x", "0123456789a", "0123456789abc", "0123456789AB"} {
		if _, err := p.JournalError(id); err == nil || !strings.HasPrefix(err.Error(), "invalid error id") {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestErrorsComponentFilterMatchesPrefix(t *testing.T) {
	h, p := startPlugin(t, manifest.PermErrorsRead)
	var groups []protocol.ErrorGroup
	for i, c := range []string{"plugin", "plugin:a", "pluginx", "daemon"} {
		groups = append(groups, protocol.ErrorGroup{ErrID: fmt.Sprintf("%012x", i), Component: c, Count: 1})
	}
	h.SetJournalErrors(protocol.ErrorsResponse{Groups: groups}, nil)
	for want, q := range map[string]string{"plugin plugin:a": "plugin", "plugin:a": "plugin:a", "": "plug", "daemon": "daemon"} {
		got, err := p.JournalErrors(protocol.ErrorsQuery{Component: q})
		var cs []string
		for _, g := range got.Groups {
			cs = append(cs, g.Component)
		}
		if err != nil || strings.Join(cs, " ") != want {
			t.Errorf("component %q: %v %v", q, cs, err)
		}
	}
}
