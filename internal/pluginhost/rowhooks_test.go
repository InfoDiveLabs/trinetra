package pluginhost

import (
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func ctlAction(id, verb string) manifest.ActionDecl {
	return manifest.ActionDecl{ID: id, Label: strings.ToUpper(id[:1]) + id[1:], MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true, Verb: verb}
}

func rowRig(t *testing.T) *ctlRig {
	t.Helper()
	r := newCtlRig(t, ctlScope(false, []string{"start", "stop"}, "web", "db-*"))
	r.deny = []string{"db-prod"}
	r.inv.add(plugin.Installed{ID: "ctl", Version: "1.0.0", State: plugin.StateEnabled, GrantedScope: ctlScope(false, []string{"start", "stop"}, "web", "db-*"),
		GrantedPlacements: []string{"action container start", "action container stop", "action container restart"},
		Manifest: manifest.Manifest{ID: "ctl", Name: "Ctl", Version: "1.0.0", HostAPI: "^1.5", Contributes: manifest.Contributes{
			Slots: []manifest.SlotDecl{
				{Slot: manifest.SlotContainerAction, ID: "start", Title: "Start", Order: 10, MinRole: manifest.RoleAdmin, States: []string{"exited", "created", "dead"}},
				{Slot: manifest.SlotContainerAction, ID: "stop", Title: "Stop", Order: 20, MinRole: manifest.RoleAdmin, States: []string{"running", "restarting", "paused"}},
				{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Restart", Order: 30, MinRole: manifest.RoleAdmin, States: []string{"running", "restarting", "paused"}},
			},
			Actions: []manifest.ActionDecl{ctlAction("start", "start"), ctlAction("stop", "stop"), ctlAction("restart", "restart")},
		}}})
	return r
}

func (r *ctlRig) hooks(object string, role manifest.Role, rows ...protocol.RowRef) plugin.RowHooksResult {
	r.t.Helper()
	res, err := r.s.UI.RowHooks(plugin.RowHooksRequest{Object: object, Rows: rows, Role: role})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func actionKeys(res plugin.RowHooksResult, key string) []string {
	var out []string
	for _, a := range res.Actions[key] {
		out = append(out, a.ActionID)
	}
	return out
}

func TestRowActionsMatrix(t *testing.T) {
	r := rowRig(t)
	rows := []protocol.RowRef{{Key: "web", State: "running"}, {Key: "db-1", State: "exited"}, {Key: "db-prod", State: "running"}, {Key: "cache", State: "running"}}
	check := func(res plugin.RowHooksResult, want map[string][]string) {
		t.Helper()
		for _, row := range rows {
			if got := actionKeys(res, row.Key); !slices.Equal(got, want[row.Key]) {
				t.Errorf("%s: %v, want %v", row.Key, got, want[row.Key])
			}
		}
	}
	res := r.hooks("container", manifest.RoleAdmin, rows...)
	check(res, map[string][]string{"web": {"stop"}, "db-1": {"start"}})
	a := res.Actions["web"][0]
	if a.PluginID != "ctl" || a.PluginName != "Ctl" || a.SlotID != "stop" || a.Label != "Stop" || !a.Mutating || !a.Ticketed {
		t.Fatalf("%+v", a)
	}
	for _, role := range []manifest.Role{manifest.RoleResponder, manifest.RoleViewer} {
		check(r.hooks("container", role, rows...), nil)
	}

	p, _ := r.inv.Get("ctl")
	p.GrantedPlacements = []string{"action container start", "action container restart"}
	r.inv.add(p)
	check(r.hooks("container", manifest.RoleAdmin, rows...), map[string][]string{"db-1": {"start"}})

	p.GrantedPlacements = nil
	r.inv.add(p)
	check(r.hooks("container", manifest.RoleAdmin, rows...), nil)

	p.GrantedPlacements = []string{"action container start", "action container stop"}
	p.State = plugin.StateInstalled
	r.inv.add(p)
	check(r.hooks("container", manifest.RoleAdmin, rows...), nil)
}

func TestRowActionsLabelledTarget(t *testing.T) {
	r := rowRig(t)
	p, _ := r.inv.Get("ctl")
	p.GrantedScope = ctlScope(false, []string{"start", "stop"}, "label")
	r.inv.add(p)
	r.details = []ContainerDetail{{Name: "cache", Labels: map[string]string{controlLabel: "true"}}, {Name: "web"}}
	res := r.hooks("container", manifest.RoleAdmin, protocol.RowRef{Key: "cache", State: "running"}, protocol.RowRef{Key: "web", State: "running"})
	if !slices.Equal(actionKeys(res, "cache"), []string{"stop"}) || len(res.Actions["web"]) != 0 {
		t.Fatalf("%+v", res.Actions)
	}
}

func issuesPlugin(id string, order int, hostAPI string) plugin.Installed {
	return plugin.Installed{ID: id, Version: "1.0.0", State: plugin.StateEnabled,
		GrantedPlacements: []string{"action error draft", "action alert ack"},
		Manifest: manifest.Manifest{ID: id, Name: id, Version: "1.0.0", HostAPI: hostAPI, Contributes: manifest.Contributes{
			Slots: []manifest.SlotDecl{
				{Slot: manifest.SlotErrorAction, ID: "draft", Title: "Draft", Order: order, MinRole: manifest.RoleAdmin, Action: "draft"},
				{Slot: manifest.SlotAlertAction, ID: "ack", Title: "Ack", Order: order, States: []string{"firing"}},
			},
			Actions: []manifest.ActionDecl{{ID: "draft", Label: "Draft", MinRole: manifest.RoleAdmin}, {ID: "ack", Label: "Ack", MinRole: manifest.RoleViewer}},
		}}}
}

func TestRowActionsUnticketed(t *testing.T) {
	r := rowRig(t)
	r.inv.add(issuesPlugin("issues", 0, "^1.5"))
	errRows := []protocol.RowRef{{Key: "e1"}, {Key: "e2"}}
	res := r.hooks("error", manifest.RoleAdmin, errRows...)
	for _, k := range []string{"e1", "e2"} {
		if got := actionKeys(res, k); !slices.Equal(got, []string{"draft"}) || res.Actions[k][0].Ticketed || res.Actions[k][0].Mutating {
			t.Fatalf("%s: %+v", k, res.Actions[k])
		}
	}
	if res := r.hooks("error", manifest.RoleViewer, errRows...); len(res.Actions) != 0 {
		t.Fatalf("viewer: %+v", res.Actions)
	}
	res = r.hooks("alert", manifest.RoleViewer, protocol.RowRef{Key: "a1", State: "firing"}, protocol.RowRef{Key: "a2", State: "acked"})
	if !slices.Equal(actionKeys(res, "a1"), []string{"ack"}) || len(res.Actions["a2"]) != 0 {
		t.Fatalf("%+v", res.Actions)
	}
}

func TestRowActionOrder(t *testing.T) {
	r := rowRig(t)
	r.inv.add(plugin.Installed{ID: "ctl", State: plugin.StateInstalled})
	mk := func(id string, orders ...int) plugin.Installed {
		in := issuesPlugin(id, 0, "^1.5")
		in.Manifest.Contributes.Slots = nil
		in.Manifest.Contributes.Actions = nil
		in.GrantedPlacements = nil
		for i, o := range orders {
			aid := string(rune('a' + i))
			in.Manifest.Contributes.Slots = append(in.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotErrorAction, ID: id + "-" + aid, Title: aid, Order: o, Action: aid})
			in.Manifest.Contributes.Actions = append(in.Manifest.Contributes.Actions, manifest.ActionDecl{ID: aid, Label: aid, MinRole: manifest.RoleViewer})
			in.GrantedPlacements = append(in.GrantedPlacements, "action error "+aid)
		}
		return in
	}
	r.inv.add(mk("zeta", 100, 100, 100, 100, 100))
	r.inv.add(mk("alpha", 100, 5, 100, 100, 100))
	res := r.hooks("error", manifest.RoleViewer, protocol.RowRef{Key: "e1"})
	var got []string
	for _, a := range res.Actions["e1"] {
		got = append(got, a.SlotID)
	}
	want := []string{"alpha-b", "alpha-a", "alpha-c", "alpha-d", "alpha-e", "zeta-a", "zeta-b", "zeta-c"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

func TestRowHooksDuplicateKeys(t *testing.T) {
	r := rowRig(t)
	web := protocol.RowRef{Key: "web", State: "running"}
	res := r.hooks("container", manifest.RoleAdmin, web, web, web)
	if got := actionKeys(res, "web"); !slices.Equal(got, []string{"stop"}) {
		t.Fatalf("%v", got)
	}
}

func TestRowHooksNilActionsNoPanic(t *testing.T) {
	r := rowRig(t)
	u := NewUI(func() plugin.Inventory { return r.inv }, nil, nil, nil, nil)
	res, err := u.RowHooks(plugin.RowHooksRequest{Object: "container", Rows: []protocol.RowRef{{Key: "web", State: "running"}}, Role: manifest.RoleAdmin})
	if err != nil || len(res.Actions) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRowHooksTicketedOnNodeRowsNone(t *testing.T) {
	r := rowRig(t)
	p, _ := r.inv.Get("ctl")
	p.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotNodeAction, ID: "stop", Title: "Stop", MinRole: manifest.RoleAdmin}}
	p.GrantedPlacements = []string{"action node stop"}
	r.inv.add(p)
	if res := r.hooks("node", manifest.RoleAdmin, protocol.RowRef{Key: "web"}); len(res.Actions) != 0 {
		t.Fatalf("%+v", res.Actions)
	}
}

func TestRowHooksCaseMismatchNone(t *testing.T) {
	r := rowRig(t)
	res := r.hooks("container", manifest.RoleAdmin, protocol.RowRef{Key: "WEB", State: "running"}, protocol.RowRef{Key: "web", State: "Running"})
	if len(res.Actions) != 0 {
		t.Fatalf("%+v", res.Actions)
	}
}

func TestRowHooksDockerOnlyForLabelGrants(t *testing.T) {
	r := rowRig(t)
	calls := 0
	r.s.UI.labelled = func() map[string]bool { calls++; return map[string]bool{"cache": true} }
	rows := []protocol.RowRef{{Key: "web", State: "running"}, {Key: "cache", State: "running"}}
	r.hooks("container", manifest.RoleAdmin, rows...)
	if calls != 0 {
		t.Fatalf("no label grant, %d lookups", calls)
	}
	p, _ := r.inv.Get("ctl")
	p.GrantedScope = ctlScope(false, []string{"start", "stop"}, "label")
	r.inv.add(p)
	res := r.hooks("container", manifest.RoleAdmin, rows...)
	if calls != 1 || !slices.Equal(actionKeys(res, "cache"), []string{"stop"}) || len(res.Actions["web"]) != 0 {
		t.Fatalf("calls=%d %+v", calls, res.Actions)
	}
}

func TestRowHooksUnsafeKeys(t *testing.T) {
	r := rowRig(t)
	r.inv.add(issuesPlugin("issues", 0, "^1.5"))
	rows := []protocol.RowRef{{Key: "ok"}, {Key: "disk full on / (résumé)"}, {Key: `dev-disk-by\x2duuid.device`}, {Key: strings.Repeat("k", 201)}}
	res := r.hooks("error", manifest.RoleAdmin, rows...)
	if len(res.Actions["ok"]) != 1 || len(res.Actions[`dev-disk-by\x2duuid.device`]) != 1 || len(res.Actions) != 2 {
		t.Fatalf("%+v", res.Actions)
	}
}

func TestLegacyContainerActionNotStatic(t *testing.T) {
	r := rowRig(t)
	p, _ := r.inv.Get("ctl")
	p.Manifest.HostAPI = "^1.3"
	r.inv.add(p)
	if res := r.hooks("container", manifest.RoleAdmin, protocol.RowRef{Key: "web", State: "running"}); len(res.Actions) != 0 {
		t.Fatalf("%+v", res.Actions)
	}
}

func TestRowHooksNoObjectActions(t *testing.T) {
	r := rowRig(t)
	for _, obj := range []string{"service", "process"} {
		res, err := r.s.UI.RowHooks(plugin.RowHooksRequest{Object: obj, Rows: []protocol.RowRef{{Key: "web", State: "running"}}, Role: manifest.RoleAdmin})
		if err != nil || len(res.Actions) != 0 || len(res.Columns) != 0 {
			t.Fatalf("%s: %+v %v", obj, res, err)
		}
	}
	if _, err := r.s.UI.RowHooks(plugin.RowHooksRequest{Object: "nope", Role: manifest.RoleAdmin}); err == nil {
		t.Fatal("unknown object must error")
	}
}

func TestSlotsSortByOrder(t *testing.T) {
	r := rowRig(t)
	got, err := r.s.UI.Slots(manifest.SlotContainerAction)
	if err != nil || len(got) != 3 || got[0].SlotID != "start" || got[0].Order != 10 || got[2].SlotID != "restart" {
		t.Fatalf("%+v %v", got, err)
	}
}
