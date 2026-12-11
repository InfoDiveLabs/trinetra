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
	if !strings.Contains(body, "This update adds where the plugin appears") || !strings.Contains(body, "New: Container details: Recent actions section") ||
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
	i := strings.Index(body, `id="plugin-push"`)
	if i < 0 || strings.Count(body[i:], "Container details: Recent actions section") != 1 {
		t.Fatalf("push form must list the placements once:\n%s", body)
	}
}
