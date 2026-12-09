package pluginhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func uiRig(t *testing.T) (*UI, *fakePlugin, *Registrar) {
	inv := newFakeInv()
	fp := startFakePlugin(t, inv, "probe")
	p := enabledPlugin("probe", manifest.PermMetricsRead)
	p.Manifest.Name = "Probe"
	p.Manifest.Contributes = manifest.Contributes{
		Slots: []manifest.SlotDecl{
			{Slot: manifest.SlotNavPage, ID: "main", Title: "Main"},
			{Slot: manifest.SlotNavPage, ID: "admin", Title: "Admin", MinRole: manifest.RoleAdmin},
			{Slot: manifest.SlotSettingsForm, ID: "settings", Title: "Settings"},
		},
		Actions: []manifest.ActionDecl{
			{ID: "read", Label: "Read", MinRole: manifest.RoleViewer},
			{ID: "restart", Label: "Restart", MinRole: manifest.RoleResponder, Mutating: true},
			{ID: "scan", Label: "Scan", MinRole: manifest.RoleViewer, Permission: manifest.PermDockerRead},
		},
	}
	inv.add(p)
	off := enabledPlugin("off")
	off.State = plugin.StateInstalled
	off.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "main", Title: "Off"}}
	inv.add(off)
	reg := NewRegistrar(control.NewTokens())
	_, _ = reg.Register("probe", []manifest.Permission{manifest.PermMetricsRead}, false)
	return NewUI(func() plugin.Inventory { return inv }, NewCaller(func() plugin.Inventory { return inv }), reg, nil, nil), fp, reg
}

func slotReq(slot manifest.Slot, id string, role manifest.Role) plugin.UIRequest {
	return plugin.UIRequest{PluginID: "probe", Request: protocol.SlotRequest{Slot: slot, SlotID: id, User: protocol.UserContext{Name: "u", Role: role}}}
}

func TestRenderSlotRequiresDeclaredSlotAndRole(t *testing.T) {
	u, fp, _ := uiRig(t)
	if _, err := u.RenderSlot(slotReq(manifest.SlotNavPage, "main", manifest.RoleViewer)); err != nil {
		t.Fatal(err)
	}
	if fp.calls.Load() != 1 {
		t.Fatal("plugin not called")
	}
	for name, r := range map[string]plugin.UIRequest{
		"admin slot as responder": slotReq(manifest.SlotNavPage, "admin", manifest.RoleResponder),
		"undeclared id":           slotReq(manifest.SlotNavPage, "nope", manifest.RoleAdmin),
		"wrong slot kind":         slotReq(manifest.SlotDashboardPanel, "main", manifest.RoleAdmin),
		"no role":                 slotReq(manifest.SlotNavPage, "main", ""),
	} {
		if _, err := u.RenderSlot(r); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := u.RenderSlot(slotReq(manifest.SlotNavPage, "admin", manifest.RoleAdmin)); err != nil {
		t.Fatal(err)
	}
	r := slotReq(manifest.SlotNavPage, "main", manifest.RoleAdmin)
	r.PluginID = "off"
	if _, err := u.RenderSlot(r); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("disabled: %v", err)
	}
}

func TestRenderSlotRefusesHostRendered(t *testing.T) {
	u, fp, _ := uiRig(t)
	_, err := u.RenderSlot(slotReq(manifest.SlotSettingsForm, "settings", manifest.RoleAdmin))
	if err == nil || !strings.Contains(err.Error(), "rendered by the host") {
		t.Fatalf("%v", err)
	}
	if fp.calls.Load() != 0 {
		t.Fatal("plugin was called")
	}
}

func actReq(action string, role manifest.Role, confirmed bool) protocol.UIActionRequest {
	return protocol.UIActionRequest{PluginID: "probe", Request: protocol.ActionRequest{Action: action, Confirmed: confirmed, User: protocol.UserContext{Role: role}}}
}

func TestInvokeActionChecksRolePermissionConfirm(t *testing.T) {
	u, fp, reg := uiRig(t)
	if _, err := u.InvokeAction(actReq("read", manifest.RoleViewer, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := u.InvokeAction(actReq("ghost", manifest.RoleAdmin, true)); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("undeclared: %v", err)
	}
	if _, err := u.InvokeAction(actReq("restart", manifest.RoleViewer, true)); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("role: %v", err)
	}
	n := fp.calls.Load()
	if _, err := u.InvokeAction(actReq("restart", manifest.RoleResponder, false)); err == nil || err.Error() != "confirmation required" {
		t.Fatalf("confirm: %v", err)
	}
	if fp.calls.Load() != n {
		t.Fatal("called without confirmation")
	}
	if _, err := u.InvokeAction(actReq("restart", manifest.RoleResponder, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := u.InvokeAction(actReq("scan", manifest.RoleAdmin, false)); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("permission: %v", err)
	}
	_, _ = reg.Register("probe", []manifest.Permission{manifest.PermDockerRead}, false)
	if _, err := u.InvokeAction(actReq("scan", manifest.RoleAdmin, false)); err != nil {
		t.Fatal(err)
	}
}

func TestSlotsListsEnabledOnly(t *testing.T) {
	u, _, _ := uiRig(t)
	offers, err := u.Slots(manifest.SlotNavPage)
	if err != nil || len(offers) != 2 {
		t.Fatalf("%+v %v", offers, err)
	}
	if offers[0].SlotID != "admin" || offers[1].SlotID != "main" || offers[0].PluginName != "Probe" ||
		offers[0].MinRole != manifest.RoleAdmin || offers[1].MinRole != manifest.RoleViewer {
		t.Fatalf("%+v", offers)
	}
	host, _ := u.Slots(manifest.SlotSettingsForm)
	if len(host) != 1 || host[0].SlotID != "settings" {
		t.Fatalf("host-rendered slots must be listed: %+v", host)
	}
	if none, _ := u.Slots(manifest.SlotAlertRules); len(none) != 0 {
		t.Fatal("unexpected offers")
	}
}
