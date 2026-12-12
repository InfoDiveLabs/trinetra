package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func containersManifest(version string, slots ...manifest.SlotDecl) manifest.Manifest {
	ctl := func(verb, label string) manifest.ActionDecl {
		return manifest.ActionDecl{ID: verb, Label: label, MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true, Verb: verb}
	}
	return manifest.Manifest{Schema: 1, ID: "demo", Name: "Containers", Version: version, Publisher: "Trinetra", Description: "d", HostAPI: "^1.5",
		Permissions: []manifest.Permission{manifest.PermDockerRead, manifest.PermDockerControl},
		PermScopes:  map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"start", "stop", "restart"}}},
		Binaries:    []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("a", 64), Size: 10}},
		Contributes: manifest.Contributes{Slots: slots, Actions: []manifest.ActionDecl{ctl("start", "Start"), ctl("stop", "Stop"), ctl("restart", "Restart")}}}
}

var containerSlots = []manifest.SlotDecl{
	{Slot: manifest.SlotContainerAction, ID: "start", Title: "Start", Order: 10},
	{Slot: manifest.SlotContainerAction, ID: "stop", Title: "Stop", Order: 20},
	{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Restart", Order: 30},
	{Slot: manifest.SlotContainerSection, ID: "recent", Title: "Recent actions"},
}

func containersStatus() plugin.Status {
	st := demoStatus()
	st.State, st.Running, st.Granted = plugin.StateInstalled, false, nil
	st.Version = "0.2.0"
	st.PackageSHA256 = strings.Repeat("c", 64)
	st.Manifest = containersManifest("0.2.0", containerSlots...)
	return st
}

func TestConsentPageListsPlacements(t *testing.T) {
	st := containersStatus()
	if err := st.Manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	m := newFakeManager(st)
	e := newPluginEnv(t, m)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	for _, want := range []string{"Appears in", "Monitoring containers: Start, Stop, Restart buttons", "Container details: Recent actions section"} {
		if !strings.Contains(body, want) {
			t.Errorf("consent page lacks %q", want)
		}
	}
	stale := st.Manifest
	stale.Contributes.Slots = nil
	old := plugin.ConsentDigest(stale, stale.Permissions, st.PackageSHA256)
	for _, d := range []string{old, ""} {
		if rr := e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"consent_digest": {d}}); rr.Code != http.StatusConflict || len(m.enabled) != 0 {
			t.Fatalf("digest %q: status %d, enabled %d", d, rr.Code, len(m.enabled))
		}
	}
	want := plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, st.PackageSHA256)
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"consent_digest": {want}}); rr.Code != http.StatusSeeOther || len(m.enabled) != 1 {
		t.Fatalf("right digest: %d", rr.Code)
	}
	if body := e.get(RoleAdmin, "/integrations/demo").Body.String(); !strings.Contains(body, "Appears in") || !strings.Contains(body, "Container details: Recent actions section") {
		t.Error("integration page lacks the placements")
	}
}

func TestPendingConsentShowsNewPlacements(t *testing.T) {
	st := containersStatus()
	st.State, st.Granted = plugin.StateEnabled, st.Manifest.Permissions
	st.Manifest = containersManifest("0.2.0", containerSlots[:3]...)
	next := containersManifest("0.3.0", containerSlots...)
	st.Pending = &plugin.PendingUpdate{Version: "0.3.0", Manifest: next, Trust: plugin.TrustVerified, PackageSHA256: strings.Repeat("d", 64),
		NewPlacements: []string{"section container recent"}}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo/enable?pending=1").Body.String()
	if !strings.Contains(body, "This update adds where the plugin appears") || !strings.Contains(body, "Container details: Recent actions section <span class=\"badge ok\">new</span>") || strings.Count(body, "Appears in") != 1 || strings.Count(body, "Container details: Recent actions section") != 1 ||
		!strings.Contains(body, "Review the ") || !strings.Contains(body, " 0.2.0 → 0.3.0 update") || !strings.Contains(body, "Approve update") || !strings.Contains(body, "Not now") || strings.Contains(body, "Grant and enable") ||
		strings.Contains(body, "This update asks for additional permissions") {
		t.Errorf("pending page wrong:\n%s", body)
	}
}

func TestUpdateWithNewPlacementsGoesToConsent(t *testing.T) {
	m := newFakeManager(containersStatus())
	m.updateRes = []plugin.UpdateResult{{ID: "demo", From: "0.1.0", To: "0.2.0", NeedsPlacements: []string{"section container recent"}}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/demo/update", nil)
	if rr.Code != http.StatusSeeOther || !strings.HasSuffix(rr.Header().Get("Location"), "/integrations/demo/enable?pending=1") {
		t.Fatalf("%d %q", rr.Code, rr.Header().Get("Location"))
	}
}

func TestPushFormListsPlacementsOnce(t *testing.T) {
	st := containersStatus()
	st.State = plugin.StateEnabled
	e := masterPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	i, j := strings.Index(body, `id="plugin-push"`), strings.Index(body, `id="plugin-about"`)
	if i < 0 || j < i || strings.Count(body[i:j], "Container details: Recent actions section") != 1 {
		t.Fatalf("push form must list the placements once:\n%s", body)
	}
}

func placedPlan(st plugin.Status, digest string) plugin.InstallPlan {
	return plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "demo", Name: "Containers", Version: st.Version, Trust: plugin.TrustVerified,
		Permissions: st.Manifest.Permissions, SHA256: st.PackageSHA256, Placements: plugin.PlacementLabels(st.Manifest), ConsentDigest: digest}}}
}

func TestInstallPlanShowsAndBindsPlacements(t *testing.T) {
	st := containersStatus()
	m := newFakeManager(st)
	m.plan = placedPlan(st, plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, st.PackageSHA256))
	m.plan.Steps = append([]plugin.PlanStep{{ID: "uptime", Name: "Uptime", Version: "1.0.0", Trust: plugin.TrustVerified, Provides: []string{"checks@1"}, For: "demo", SHA256: "aa11",
		Placements: []string{"Dashboard: Checks down tile"}}}, m.plan.Steps...)
	e := newPluginEnv(t, m)
	body := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"demo"}}).Body.String()
	if strings.Count(body, "Appears in") != 2 || !strings.Contains(body, "Monitoring containers: Start, Stop, Restart buttons") || !strings.Contains(body, "Dashboard: Checks down tile") {
		t.Fatalf("plan page lacks placements:\n%s", body)
	}
}

func TestInstallPlanRefusesPlacementsNotInReviewedDigest(t *testing.T) {
	st := containersStatus()
	stale := st.Manifest
	stale.Contributes.Slots = nil
	for _, c := range []struct {
		name, digest string
		ok           bool
	}{
		{"stale", plugin.ConsentDigest(stale, stale.Permissions, st.PackageSHA256), false},
		{"missing", "", false},
		{"reviewed", plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, st.PackageSHA256), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newFakeManager(st)
			m.plan = placedPlan(st, c.digest)
			e := newPluginEnv(t, m)
			form := map[string][]string{"ref": {"demo"}, "plan_digest": {plugin.DepsDigest(m.plan.Steps)}, "confirm_plan": {"1"}}
			rr := e.post(RoleAdmin, "/integrations/install-plan", form)
			if !c.ok {
				if rr.Code != http.StatusConflict || len(m.enabled) != 0 {
					t.Fatalf("status %d enabled %d", rr.Code, len(m.enabled))
				}
				return
			}
			if rr.Code != http.StatusSeeOther || len(m.enabled) != 1 || m.enabled[0].ConsentDigest != c.digest {
				t.Fatalf("status %d enabled %+v", rr.Code, m.enabled)
			}
		})
	}
}
