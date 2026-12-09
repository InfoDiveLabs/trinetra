package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func deliverRig(t *testing.T) (*Caller, *fakeInv, *fakePlugin) {
	c, inv, fp := callerRig(t)
	inv.add(enabledPlugin("probe", manifest.PermAlertsDeliver))
	return c, inv, fp
}

func TestDeliverCallsPluginWithSettingsAndAlert(t *testing.T) {
	c, _, fp := deliverRig(t)
	var gotMethod string
	var got protocol.DeliverRequest
	fp.handler = func(req protocol.Request) (any, string) {
		gotMethod = req.Method
		_ = json.Unmarshal(req.Params, &got)
		return protocol.DeliverResponse{}, ""
	}
	want := protocol.DeliverRequest{Kind: "teams", Settings: map[string]string{"url": "https://x"},
		Alert: protocol.DeliverAlert{Key: "disk:/", Title: "Disk", Body: "91%", Severity: "warning", Kind: "fire", Source: "core", Node: "n1", Time: 42}}
	if err := c.Deliver(context.Background(), "probe", want); err != nil {
		t.Fatal(err)
	}
	if gotMethod != protocol.CallDeliver || got.Kind != "teams" || got.Settings["url"] != "https://x" || got.Alert != want.Alert {
		t.Fatalf("method=%q got=%+v", gotMethod, got)
	}
}

func TestDeliverReturnsPluginError(t *testing.T) {
	c, _, fp := deliverRig(t)
	fp.handler = func(protocol.Request) (any, string) { return nil, "teams said 500" }
	err := c.Deliver(context.Background(), "probe", protocol.DeliverRequest{Kind: "teams"})
	if err == nil || err.Error() != "teams said 500" {
		t.Fatalf("%v", err)
	}
}

func TestDeliverTimesOutAfter10s(t *testing.T) {
	if protocol.DeliverTimeout != 10*time.Second {
		t.Fatalf("DeliverTimeout = %v, want 10s", protocol.DeliverTimeout)
	}
	c, _, fp := deliverRig(t)
	c.deliverTimeout = 200 * time.Millisecond
	fp.handler = func(protocol.Request) (any, string) {
		<-fp.hold
		return nil, ""
	}
	start := time.Now()
	err := c.Deliver(context.Background(), "probe", protocol.DeliverRequest{Kind: "teams"})
	if !errors.Is(err, protocol.ErrDeadline) {
		t.Fatalf("want deadline error, got %v", err)
	}
	if el := time.Since(start); el > 600*time.Millisecond {
		t.Fatalf("took %v", el)
	}
}

func TestDeliverRefusesOversizedBody(t *testing.T) {
	c, _, fp := deliverRig(t)
	err := c.Deliver(context.Background(), "probe", protocol.DeliverRequest{Kind: "teams",
		Alert: protocol.DeliverAlert{Body: strings.Repeat("x", protocol.MaxDeliverBody+1)}})
	if !errors.Is(err, protocol.ErrTooLarge) {
		t.Fatalf("%v", err)
	}
	if fp.calls.Load() != 0 {
		t.Fatal("plugin was called")
	}
}

func TestDeliverNeedsRunningEnabledGrantedPlugin(t *testing.T) {
	c, inv, fp := callerRig(t)
	req := protocol.DeliverRequest{Kind: "teams"}
	if err := c.Deliver(context.Background(), "probe", req); !errors.Is(err, protocol.ErrNotRunning) {
		t.Fatalf("unregistered plugin: %v", err)
	}
	disabled := enabledPlugin("probe", manifest.PermAlertsDeliver)
	disabled.State = plugin.StateInstalled
	inv.add(disabled)
	if err := c.Deliver(context.Background(), "probe", req); !errors.Is(err, protocol.ErrNotRunning) {
		t.Fatalf("disabled plugin: %v", err)
	}
	inv.add(enabledPlugin("probe", manifest.PermMetricsRead))
	if err := c.Deliver(context.Background(), "probe", req); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("not granted: %v", err)
	}
	if fp.calls.Load() != 0 {
		t.Fatal("plugin was called")
	}
}
