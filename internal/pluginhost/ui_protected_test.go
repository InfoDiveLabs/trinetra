package pluginhost

import (
	"errors"
	"slices"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func protRig(t *testing.T, widgets []protocol.Widget) *ctlRig {
	t.Helper()
	r := newCtlRig(t, ctlScope(false, allVerbs, "all"))
	for _, n := range ctlNames {
		r.details = append(r.details, ContainerDetail{ID: cid(n), Name: n, Facts: factsOf(cid(n)), Labels: map[string]string{composeProjectLabel: "shop"}})
	}
	r.details[3].Labels = map[string]string{composeProjectLabel: "lab"}
	r.own = Own{ContainerID: cid("web-2")}
	r.deny = []string{"db"}
	fp := startFakePlugin(t, r.inv, "ctl")
	fp.handler = func(protocol.Request) (any, string) { return protocol.RenderResult{Widgets: widgets}, "" }
	p, _ := r.inv.Get("ctl")
	p.Manifest.Contributes = manifest.Contributes{
		Slots: []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "main", Title: "Main"}, {Slot: manifest.SlotContainerAction, ID: "act", Title: "Act"}},
		Actions: []manifest.ActionDecl{
			{ID: "restart", Label: "Restart", MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true, Verb: "restart"},
			{ID: "refresh", Label: "Refresh", MinRole: manifest.RoleViewer},
		},
	}
	r.inv.add(p)
	return r
}

func (r *ctlRig) render(slot manifest.Slot, id, container string) []protocol.Widget {
	r.t.Helper()
	res, err := r.s.UI.RenderSlot(plugin.UIRequest{PluginID: "ctl", Request: protocol.SlotRequest{Slot: slot, SlotID: id,
		Context: protocol.SlotContext{Container: container}, User: protocol.UserContext{Name: "alice", Role: manifest.RoleAdmin}}})
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Widgets
}

func TestRenderHidesRowActionsOnProtectedContainers(t *testing.T) {
	targets := []string{"web-1", "web-2", "db", "lab", "gone"}
	tw := &protocol.TableWidget{Columns: []string{"name"}}
	for _, n := range targets {
		tw.Rows = append(tw.Rows, []string{n})
		tw.RowActions = append(tw.RowActions, []string{"restart", "refresh"})
		tw.RowTargets = append(tw.RowTargets, n)
	}
	r := protRig(t, []protocol.Widget{{Kind: protocol.WidgetTable, Table: tw}})
	got := r.render(manifest.SlotNavPage, "main", "")[0].Table
	want := [][]string{{"restart", "refresh"}, {"refresh"}, {"refresh"}, {"restart", "refresh"}, {"refresh"}}
	if len(got.RowActions) != len(want) || len(got.Rows) != len(targets) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if !slices.Equal(got.RowActions[i], want[i]) {
			t.Fatalf("row %s: %v, want %v", targets[i], got.RowActions[i], want[i])
		}
	}
	if _, err := r.clicked("restart", "web-2"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("the host must still refuse the own container: %v", err)
	}
	if _, err := r.clicked("restart", "db"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("the host must still refuse a denied container: %v", err)
	}
	if _, err := r.clicked("restart", "web-1"); err != nil {
		t.Fatal(err)
	}
}

func TestRenderHidesAllContainerActionsWhenOwnUnknown(t *testing.T) {
	tw := &protocol.TableWidget{Columns: []string{"name"}, Rows: [][]string{{"web-1"}}, RowActions: [][]string{{"restart"}}, RowTargets: []string{"web-1"}}
	r := protRig(t, []protocol.Widget{{Kind: protocol.WidgetTable, Table: tw}})
	r.own = Own{Unknown: true}
	if got := r.render(manifest.SlotNavPage, "main", "")[0].Table; len(got.RowActions[0]) != 0 {
		t.Fatalf("%v", got.RowActions)
	}
}

func TestRenderDropsDrawerActionsOnProtectedContainer(t *testing.T) {
	ws := []protocol.Widget{
		{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "state"}},
		{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart"}},
		{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "restart"}},
		{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "refresh"}},
	}
	r := protRig(t, ws)
	kinds := func(ws []protocol.Widget) []string {
		var out []string
		for _, w := range ws {
			out = append(out, string(w.Kind))
		}
		return out
	}
	if got := kinds(r.render(manifest.SlotContainerAction, "act", "web-2")); !slices.Equal(got, []string{"text", "action"}) {
		t.Fatalf("own container: %v", got)
	}
	if got := kinds(r.render(manifest.SlotContainerAction, "act", "web-1")); len(got) != 4 {
		t.Fatalf("plain container: %v", got)
	}
}

func TestWouldRefuseProjectWithProtectedMember(t *testing.T) {
	r := protRig(t, nil)
	if !r.s.Host.wouldRefuse(manifest.PermDockerUpdate, "shop") {
		t.Fatal("shop holds Trinetra's own container")
	}
	if r.s.Host.wouldRefuse(manifest.PermDockerUpdate, "lab") {
		t.Fatal("lab holds no protected container")
	}
	if r.s.Host.wouldRefuse(manifest.PermDockerPrune, "host") {
		t.Fatal("prune takes no targets")
	}
}
