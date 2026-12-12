package pluginhost

import (
	"errors"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func placementRig(t *testing.T, d manifest.SlotDecl, granted []string, perms ...manifest.Permission) (*UI, *fakePlugin) {
	inv := newFakeInv()
	fp := startFakePlugin(t, inv, "probe")
	p := enabledPlugin("probe", perms...)
	p.Manifest.HostAPI = "^1.5"
	p.Manifest.Contributes.Slots = []manifest.SlotDecl{d}
	p.GrantedPlacements = granted
	inv.add(p)
	reg := NewRegistrar(control.NewTokens())
	_, _ = reg.Register("probe", perms, false)
	return NewUI(func() plugin.Inventory { return inv }, NewCaller(func() plugin.Inventory { return inv }), reg, nil, nil), fp
}

func TestPlacementSlotsNeedConsent(t *testing.T) {
	cases := []struct {
		name  string
		d     manifest.SlotDecl
		line  string
		perms []manifest.Permission
	}{
		{"container.section", manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "s", Title: "S"}, "section container s", nil},
		{"host.section", manifest.SlotDecl{Slot: manifest.SlotHostSection, ID: "s", Title: "S"}, "section host s", nil},
		{"alert.section", manifest.SlotDecl{Slot: manifest.SlotAlertSection, ID: "s", Title: "S"}, "section alert s", []manifest.Permission{manifest.PermAlertsRead}},
		{"nav monitor", manifest.SlotDecl{Slot: manifest.SlotNavPage, ID: "s", Title: "S", Section: "monitor"}, "nav monitor s", nil},
		{"nav settings", manifest.SlotDecl{Slot: manifest.SlotNavPage, ID: "s", Title: "S", Section: "settings"}, "nav settings s", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u, fp := placementRig(t, c.d, nil, c.perms...)
			offers, err := u.Slots(c.d.Slot)
			if err != nil || len(offers) != 0 {
				t.Errorf("an unconsented placement is offered: %v %v", offers, err)
			}
			_, err = u.RenderSlot(plugin.UIRequest{PluginID: "probe", Request: protocol.SlotRequest{Slot: c.d.Slot, SlotID: "s", User: protocol.UserContext{Role: manifest.RoleAdmin}}})
			if !errors.Is(err, protocol.ErrPermissionDenied) || fp.calls.Load() != 0 {
				t.Errorf("RenderSlot = %v, plugin calls %d", err, fp.calls.Load())
			}
			u, _ = placementRig(t, c.d, []string{c.line}, c.perms...)
			if offers, _ := u.Slots(c.d.Slot); len(offers) != 1 {
				t.Errorf("a consented placement is not offered: %v", offers)
			}
		})
	}
}

func TestAlertSectionNeedsAlertsRead(t *testing.T) {
	d := manifest.SlotDecl{Slot: manifest.SlotAlertSection, ID: "s", Title: "S"}
	u, fp := placementRig(t, d, []string{"section alert s"})
	if offers, _ := u.Slots(d.Slot); len(offers) != 0 {
		t.Errorf("offered without alerts.read: %v", offers)
	}
	_, err := u.RenderSlot(plugin.UIRequest{PluginID: "probe", Request: protocol.SlotRequest{Slot: d.Slot, SlotID: "s", User: protocol.UserContext{Role: manifest.RoleAdmin}}})
	if !errors.Is(err, protocol.ErrPermissionDenied) || fp.calls.Load() != 0 {
		t.Errorf("RenderSlot = %v, calls %d", err, fp.calls.Load())
	}
}

func TestOlderPluginsKeepTheirSlots(t *testing.T) {
	inv := newFakeInv()
	p := enabledPlugin("probe")
	p.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotHostSection, ID: "s", Title: "S"}}
	inv.add(p)
	u := NewUI(func() plugin.Inventory { return inv }, nil, nil, nil, nil)
	if offers, _ := u.Slots(manifest.SlotHostSection); len(offers) != 1 {
		t.Errorf("a host_api 1.1 plugin lost its section: %v", offers)
	}
}

func TestPre15PluginsNeverGetNewSlots(t *testing.T) {
	for _, d := range []manifest.SlotDecl{
		{Slot: manifest.SlotAlertSection, ID: "s", Title: "S"},
		{Slot: manifest.SlotNavPage, ID: "s", Title: "S", Section: "monitor"},
	} {
		u, fp := placementRig(t, d, nil, manifest.PermAlertsRead)
		inv := u.inventory()
		p, _ := inv.Get("probe")
		p.Manifest.HostAPI = "^1.4"
		inv.(*fakeInv).add(p)
		if offers, _ := u.Slots(d.Slot); len(offers) != 0 {
			t.Errorf("%s offered at 1.4: %v", d.Slot, offers)
		}
		_, err := u.RenderSlot(plugin.UIRequest{PluginID: "probe", Request: protocol.SlotRequest{Slot: d.Slot, SlotID: "s", User: protocol.UserContext{Role: manifest.RoleAdmin}}})
		if !errors.Is(err, protocol.ErrPermissionDenied) || fp.calls.Load() != 0 {
			t.Errorf("%s rendered at 1.4: %v, calls %d", d.Slot, err, fp.calls.Load())
		}
	}
}

func TestLegacyInstallStillRendersItsSections(t *testing.T) {
	for _, d := range []manifest.SlotDecl{
		{Slot: manifest.SlotContainerSection, ID: "s", Title: "S"},
		{Slot: manifest.SlotHostSection, ID: "s", Title: "S"},
	} {
		u, fp := placementRig(t, d, nil)
		inv := u.inventory()
		p, _ := inv.Get("probe")
		p.Manifest.HostAPI = "^1.4"
		inv.(*fakeInv).add(p)
		if offers, _ := u.Slots(d.Slot); len(offers) != 1 {
			t.Errorf("%s vanished after the upgrade: %v", d.Slot, offers)
		}
		if _, err := u.RenderSlot(plugin.UIRequest{PluginID: "probe", Request: protocol.SlotRequest{Slot: d.Slot, SlotID: "s", User: protocol.UserContext{Role: manifest.RoleAdmin}}}); err != nil || fp.calls.Load() != 1 {
			t.Errorf("%s: %v, calls %d", d.Slot, err, fp.calls.Load())
		}
	}
}
