package trinetra

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func installLocalPluginUI(t *testing.T, ui plugin.UI) {
	t.Helper()
	setLocalPluginUI(ui)
	t.Cleanup(func() { setLocalPluginUI(nil) })
}

func connectRelayChild(t *testing.T, m *rpcTestMaster, name string) string {
	t.Helper()
	var sh *fleet.Shipper
	nodeID, childSh, stop := m.connect(name, func(f fleet.Frame) { handleRPCFrame(fakeLogsAPI{}, sh, funcLog(t.Logf), f) })
	sh = childSh
	t.Cleanup(stop)
	t.Cleanup(func() { drainRPCSemForTest(t) })
	return nodeID
}

func TestRelayRenderRoundTrip(t *testing.T) {
	m := newRPCTestMaster(t)
	ui := &fleetFakeUI{
		render: protocol.RenderResult{Widgets: []protocol.Widget{{Kind: "stat", Title: "Up", Stat: &protocol.StatWidget{Value: "99"}}}},
		slots:  []plugin.SlotOffer{{PluginID: "p", Slot: manifest.SlotNavPage, SlotID: "main", Title: "P"}},
		action: protocol.ActionResult{OK: true, Message: "done"},
	}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}

	res, err := relay.RelayRender(plugin.UIRequest{PluginID: "p", Node: nodeID, Request: protocol.SlotRequest{Slot: manifest.SlotNavPage, SlotID: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Widgets) != 1 || res.Widgets[0].Stat == nil || res.Widgets[0].Stat.Value != "99" {
		t.Fatalf("render = %+v", res)
	}
	if len(ui.gotRend) != 1 || ui.gotRend[0].Node != "" || ui.gotRend[0].PluginID != "p" {
		t.Fatalf("child saw %+v", ui.gotRend)
	}

	offers, err := relay.RelaySlots(nodeID, manifest.SlotNavPage)
	if err != nil || len(offers) != 1 || offers[0].SlotID != "main" || ui.gotSlot[0] != manifest.SlotNavPage {
		t.Fatalf("slots = %+v err %v", offers, err)
	}

	act, err := relay.RelayAction(protocol.UIActionRequest{PluginID: "p", Node: nodeID, Request: protocol.ActionRequest{Action: "go"}})
	if err != nil || !act.OK || act.Message != "done" || ui.gotAct[0].Node != "" {
		t.Fatalf("action = %+v err %v", act, err)
	}
}

func TestRelayRenderChildErrorBecomesError(t *testing.T) {
	m := newRPCTestMaster(t)
	installLocalPluginUI(t, &fleetFakeUI{err: errors.New("plugin exploded")})
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}
	_, err := relay.RelayRender(plugin.UIRequest{PluginID: "p", Node: nodeID})
	if err == nil || err.Error() != "node "+nodeID+": plugin exploded" {
		t.Fatalf("err = %v", err)
	}
	if _, err := relay.RelayRender(plugin.UIRequest{PluginID: "p", Node: "ghost"}); err == nil {
		t.Fatal("render on a disconnected node succeeded")
	}
}

func TestRelayResolvesNodeNames(t *testing.T) {
	m := newRPCTestMaster(t)
	installLocalPluginUI(t, &fleetFakeUI{render: protocol.RenderResult{Widgets: []protocol.Widget{{Kind: "text"}}}})
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg, resolve: nodeResolver(func() []fleet.Node { return []fleet.Node{{ID: nodeID, Name: "web-1"}} })}
	if _, err := relay.RelayRender(plugin.UIRequest{PluginID: "p", Node: "WEB-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.RelayRender(plugin.UIRequest{PluginID: "p", Node: "nope"}); err == nil {
		t.Fatal("unknown node resolved")
	}
}

func TestChildRPCRenderRespectsCap(t *testing.T) {
	big := protocol.RenderResult{Widgets: []protocol.Widget{{Kind: "text", Text: &protocol.TextWidget{Text: strings.Repeat("a", protocol.MaxMessageBytes+10)}}}}
	installLocalPluginUI(t, &fleetFakeUI{render: big})
	res := dispatchRPC(nil, rpcFrameData{ID: "1", Method: rpcPluginRender, Args: []byte(`{"plugin_id":"p"}`)})
	if res.OK || res.Error != "too large" {
		t.Fatalf("res = %+v", res)
	}
	quoteHeavy := protocol.RenderResult{Widgets: []protocol.Widget{{Kind: "text", Text: &protocol.TextWidget{Text: strings.Repeat("\"", protocol.MaxMessageBytes/2+100)}}}}
	installLocalPluginUI(t, &fleetFakeUI{render: quoteHeavy})
	res = dispatchRPC(nil, rpcFrameData{ID: "2", Method: rpcPluginRender, Args: []byte(`{"plugin_id":"p"}`)})
	if res.OK || res.Error != "too large" {
		t.Fatalf("escaped payload over the post cap accepted: ok=%v err=%q", res.OK, res.Error)
	}
}

func TestChildRPCUnknownStillUnknown(t *testing.T) {
	res := dispatchRPC(nil, rpcFrameData{ID: "1", Method: "plugin_nope"})
	if res.OK || res.Error != "unknown method" {
		t.Fatalf("res = %+v", res)
	}
	setLocalPluginUI(nil)
	res = dispatchRPC(nil, rpcFrameData{ID: "1", Method: rpcPluginRender, Args: []byte(`{}`)})
	if res.OK || res.Error != protocol.ErrUnavailable.Error() {
		t.Fatalf("res without local UI = %+v", res)
	}
}

func TestRelayedActionIsMarkedFleet(t *testing.T) {
	m := newRPCTestMaster(t)
	ui := &fleetFakeUI{action: protocol.ActionResult{OK: true}}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}

	_, err := relay.RelayAction(protocol.UIActionRequest{PluginID: "p", Node: nodeID, Via: "web", Reauth: 1234, TypedHost: "web-1",
		Request: protocol.ActionRequest{Action: "go", Ticket: "forged"}})
	if err != nil {
		t.Fatal(err)
	}
	got := ui.gotAct[0]
	if got.Via != "fleet" || got.Reauth != 1234 || got.TypedHost != "web-1" || got.Request.Ticket != "" {
		t.Fatalf("child saw %+v", got)
	}
}

func TestRelayRefusalRoundTrip(t *testing.T) {
	m := newRPCTestMaster(t)
	ui := &fleetFakeUI{refusal: plugin.ActionRefusalResult{Reason: "never started", NeverStarted: true}}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}

	got, err := relay.RelayRefusal(plugin.ActionRefusalRequest{PluginID: "p", Node: nodeID, Action: "start", Container: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Reason != "never started" || !got.NeverStarted {
		t.Fatalf("result %+v", got)
	}
	if len(ui.gotRefusal) != 1 || ui.gotRefusal[0].Container != "db" || ui.gotRefusal[0].Node != "" {
		t.Fatalf("child saw %+v", ui.gotRefusal)
	}
}

func TestRelayUnknownMethodIsUnavailable(t *testing.T) {
	m := newRPCTestMaster(t)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}
	var out plugin.ActionRefusalResult
	if err := relay.call(nodeID, "plugin_nope", struct{}{}, &out); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("an old child's unknown method: %v", err)
	}
}

func TestRelayRowHooksRoundTrip(t *testing.T) {
	m := newRPCTestMaster(t)
	ui := &fleetFakeUI{hooks: plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"db": {{PluginID: "p", ActionID: "stop", Ticketed: true}}}}}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}

	got, err := relay.RelayRowHooks(plugin.RowHooksRequest{Node: nodeID, Object: "container", Rows: []protocol.RowRef{{Key: "db"}}, Role: manifest.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Actions["db"]) != 1 || got.Actions["db"][0].ActionID != "stop" || !got.Actions["db"][0].Ticketed {
		t.Fatalf("result %+v", got)
	}
	if len(ui.gotHooks) != 1 || ui.gotHooks[0].Node != "" || ui.gotHooks[0].Role != manifest.RoleAdmin || ui.gotHooks[0].Rows[0].Key != "db" {
		t.Fatalf("child saw %+v", ui.gotHooks)
	}
}

func TestRelayStatTilesRoundTrip(t *testing.T) {
	m := newRPCTestMaster(t)
	ui := &fleetFakeUI{tiles: []plugin.StatTile{{PluginID: "p", SlotID: "down", Title: "Down", Stat: protocol.StatWidget{Value: "3", Tone: "warn"}}}}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	relay := &pluginRelay{hub: m.hub, rpc: m.reg}

	got, err := relay.RelayStatTiles(plugin.StatTilesRequest{Node: nodeID, Role: manifest.RoleViewer})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Stat.Value != "3" || got[0].Title != "Down" {
		t.Fatalf("result %+v", got)
	}
	if len(ui.gotStats) != 1 || ui.gotStats[0] != manifest.RoleViewer {
		t.Fatalf("child saw %+v", ui.gotStats)
	}
}

func TestRelayOversizedColumnLeavesOtherPluginsAlone(t *testing.T) {
	m := newRPCTestMaster(t)
	huge := strings.Repeat("x", 1<<20)
	ui := &fleetFakeUI{}
	ui.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		switch r.Part {
		case plugin.PartActions:
			res := plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{}}
			for _, row := range r.Rows {
				res.Actions[row.Key] = []plugin.RowAction{{PluginID: "act", ActionID: "stop"}}
			}
			return res, nil
		case plugin.PartColumns:
			if r.PluginID == "" {
				return plugin.RowHooksResult{Columns: []plugin.RowColumn{{PluginID: "big", PluginName: "Big", SlotID: "b", Title: "Big col"}, {PluginID: "ok", PluginName: "Ok", SlotID: "o", Title: "Ok col"}}}, nil
			}
			col := plugin.RowColumn{PluginID: r.PluginID, SlotID: map[string]string{"big": "b", "ok": "o"}[r.PluginID], Cells: map[string]protocol.Cell{}}
			for _, row := range r.Rows {
				col.Cells[row.Key] = protocol.Cell{Text: "v"}
			}
			if r.PluginID == "big" {
				col.Cells[r.Rows[0].Key] = protocol.Cell{Text: huge}
			}
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{col}}, nil
		}
		return plugin.RowHooksResult{}, errors.New("a relayed request must name a part")
	}
	installLocalPluginUI(t, ui)
	nodeID := connectRelayChild(t, m, "web-1")
	mgr := plugin.Compose(nil, nil, nil, relayOnly{r: &pluginRelay{hub: m.hub, rpc: m.reg}})

	rows := make([]protocol.RowRef, 500)
	for i := range rows {
		rows[i] = protocol.RowRef{Key: fmt.Sprintf("c%03d", i)}
	}
	req := plugin.RowHooksRequest{Node: nodeID, Object: "container", Rows: rows, Role: manifest.RoleAdmin}
	var got plugin.RowHooksResult
	var err error
	for i := 0; i < 100; i++ {
		if got, err = mgr.RowHooks(req); err != nil {
			t.Fatal(err)
		}
		if len(got.Columns) == 2 && got.Columns[1].Cells != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(got.Actions) != 500 {
		t.Fatalf("%d rows kept their actions", len(got.Actions))
	}
	if len(got.Columns) != 2 || got.Columns[0].PluginID != "big" || !got.Columns[0].Failing || got.Columns[0].Title != "Big col" {
		t.Fatalf("%+v", got.Columns)
	}
	if ok := got.Columns[1]; ok.PluginID != "ok" || ok.Failing || len(ok.Cells) != 500 {
		t.Fatalf("ok column: failing=%v cells=%d", ok.Failing, len(ok.Cells))
	}
}

type relayOnly struct {
	plugin.FleetOps
	r *pluginRelay
}

func (o relayOnly) RelayRowHooks(q plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	return o.r.RelayRowHooks(q)
}
