package plugin

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

var (
	startSlot   = manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "start", Title: "Start", Order: 10}
	stopSlot    = manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "stop", Title: "Stop", Order: 20}
	restartSlot = manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Restart", Order: 30}
	recentSlot  = manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "recent", Title: "Recent actions"}
	noiseColumn = manifest.SlotDecl{Slot: manifest.SlotAlertColumn, ID: "noise", Title: "Noise"}
	downStat    = manifest.SlotDecl{Slot: manifest.SlotDashboardStat, ID: "down", Title: "Checks down"}
	noiseNav    = manifest.SlotDecl{Slot: manifest.SlotNavPage, ID: "noise", Title: "Noise", Section: "monitor"}
	plainNav    = manifest.SlotDecl{Slot: manifest.SlotNavPage, ID: "about", Title: "About"}
)

func m15(slots ...manifest.SlotDecl) manifest.Manifest {
	ctl := func(verb, label string) manifest.ActionDecl {
		return manifest.ActionDecl{ID: verb, Label: label, MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true, Verb: verb}
	}
	return manifest.Manifest{Schema: 1, ID: "containers", Name: "Containers", Version: "0.2.0", Publisher: "Trinetra", Description: "d", HostAPI: "^1.5",
		Permissions: []manifest.Permission{manifest.PermDockerRead, manifest.PermDockerControl},
		PermScopes:  map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"start", "stop", "restart"}}},
		Binaries:    []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("a", 64), Size: 10}},
		Contributes: manifest.Contributes{Slots: slices.Clone(slots), Actions: []manifest.ActionDecl{ctl("start", "Start"), ctl("stop", "Stop"), ctl("restart", "Restart")}}}
}

func mustValid(t *testing.T, m manifest.Manifest) manifest.Manifest {
	t.Helper()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestConsentDigestCoversPlacements(t *testing.T) {
	sha := strings.Repeat("cd", 32)
	a := mustValid(t, m15(stopSlot))
	b := mustValid(t, m15(stopSlot, recentSlot))
	if ConsentDigest(a, a.Permissions, sha) == ConsentDigest(b, b.Permissions, sha) {
		t.Fatal("adding a placement did not change the digest")
	}
	c := m15(stopSlot)
	c.Contributes.Slots[0].Order = 99
	c.Contributes.Slots[0].States = []string{"running"}
	mustValid(t, c)
	if ConsentDigest(a, a.Permissions, sha) != ConsentDigest(c, c.Permissions, sha) {
		t.Fatal("order or states changed the digest")
	}
	d := m15(stopSlot, plainNav)
	if ConsentDigest(a, a.Permissions, sha) != ConsentDigest(mustValid(t, d), d.Permissions, sha) {
		t.Fatal("a nav page under Plugins changed the digest")
	}
	if !HasConsentDetails(m15(recentSlot)) {
		t.Fatal("a manifest with placements has consent details")
	}
	plain := m15(plainNav)
	plain.PermScopes, plain.Permissions, plain.Contributes.Actions = nil, []manifest.Permission{manifest.PermDockerRead}, nil
	if HasConsentDetails(mustValid(t, plain)) {
		t.Fatal("no placements and no scope: no consent details")
	}
}

func TestConsentDigestOnlyFromValidManifest(t *testing.T) {
	sha := strings.Repeat("cd", 32)
	good := mustValid(t, m15(stopSlot, recentSlot))
	forged := m15(stopSlot, recentSlot)
	forged.Contributes.Slots[0].Action = "stop\x00\x02placement nav monitor x"
	if forged.Validate() == nil {
		t.Fatal("forged manifest validates")
	}
	if ConsentDigest(forged, forged.Permissions, sha) == ConsentDigest(good, good.Permissions, sha) {
		t.Fatal("an invalid manifest digests like a valid one")
	}
	if !HasConsentDetails(forged) {
		t.Fatal("an invalid manifest with placements must need a digest")
	}
}

func TestConsentDigestCoversSectionsBelow15(t *testing.T) {
	m := manifest.Manifest{Schema: 1, ID: "containers", Name: "Containers", Version: "0.1.0", Publisher: "Trinetra", HostAPI: "^1.4",
		Permissions: []manifest.Permission{manifest.PermDockerRead, manifest.PermLogsFiles}, LogFiles: []string{"/var/log/nginx/*.log"},
		Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotContainerSection, ID: "recent", Title: "Recent actions"}}}}
	sha := strings.Repeat("ab", 32)
	plain := m
	plain.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotDashboardPanel, ID: "p", Title: "P"}}
	none := m
	none.Contributes.Slots = nil
	if ConsentDigest(plain, plain.Permissions, sha) != ConsentDigest(none, none.Permissions, sha) {
		t.Error("a slot that is not a placement changed the digest")
	}
	if ConsentDigest(m, m.Permissions, sha) == ConsentDigest(none, none.Permissions, sha) {
		t.Error("a container section below 1.5 is not covered by the digest")
	}
}

func TestPlacementsAdded(t *testing.T) {
	granted := []string{"action container stop", "section container recent"}
	next := []string{"action container start", "action container stop", "stat dashboard down"}
	if got := PlacementsAdded(granted, next); !reflect.DeepEqual(got, []string{"action container start", "stat dashboard down"}) {
		t.Fatalf("got %q", got)
	}
	if got := PlacementsAdded(granted, granted[:1]); got != nil {
		t.Fatalf("removal needs nothing: %q", got)
	}
	if got := PlacementsAdded(nil, nil); got != nil {
		t.Fatalf("got %q", got)
	}
}

func TestPlacementLabels(t *testing.T) {
	m := mustValid(t, m15(restartSlot, stopSlot, startSlot, recentSlot, noiseColumn, downStat, noiseNav, plainNav))
	want := []string{
		"Monitoring containers: Start, Stop, Restart buttons",
		"Container details: Recent actions section",
		"Alerts: Noise column",
		"Dashboard: Checks down tile",
		"Sidebar, under Monitor: Noise",
	}
	if got := PlacementLabels(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := PlacementLabelsFor(m, []string{"stat dashboard down", "action container stop"}); !reflect.DeepEqual(got, []string{"Monitoring containers: Stop button", "Dashboard: Checks down tile"}) {
		t.Fatalf("subset %q", got)
	}
	old := m
	old.HostAPI = "^1.4"
	if got := PlacementLabels(old); !reflect.DeepEqual(got, []string{"Container details: Recent actions section", "Sidebar, under Monitor: Noise"}) {
		t.Fatalf("below 1.5 shows its sections and nav pages only: %q", got)
	}
	bad := m15(manifest.SlotDecl{Slot: manifest.SlotDashboardStat, ID: "x", Title: "A\x1b[2Jb"})
	if got := PlacementLabels(bad); len(got) != 1 || strings.ContainsRune(got[0], '\x1b') {
		t.Fatalf("unsanitised %q", got)
	}
}

func TestPlacementGranted(t *testing.T) {
	rec := Installed{GrantedPlacements: []string{"action container stop"}}
	if !rec.PlacementGranted("action container stop") || rec.PlacementGranted("action container start") || (Installed{}).PlacementGranted("action container stop") {
		t.Fatal("PlacementGranted wrong")
	}
}

func TestPlacementLabelsKeepDistinctPlacements(t *testing.T) {
	twin := manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Stop", Order: 30}
	m := mustValid(t, m15(stopSlot, twin))
	if got := PlacementLabels(m); !reflect.DeepEqual(got, []string{"Monitoring containers: Stop, Stop buttons"}) {
		t.Fatalf("got %q", got)
	}
	node := func(id string) manifest.SlotDecl {
		return manifest.SlotDecl{Slot: manifest.SlotNodeAction, ID: id, Title: "Restart", Action: "restart"}
	}
	if got := PlacementLabels(m15(node("a"), node("b"))); !reflect.DeepEqual(got, []string{"Fleet nodes: Restart button"}) {
		t.Fatalf("one placement, two slots: %q", got)
	}
}

func TestEverySlotPlacementHasAScreen(t *testing.T) {
	for _, s := range manifest.V1Slots {
		m := m15(manifest.SlotDecl{Slot: s, ID: "x", Title: "X", Section: "monitor"})
		if p := manifest.Placements(m); len(p) > 0 && len(PlacementLabels(m)) != 1 {
			t.Errorf("%s yields %q but no screen", s, p)
		}
	}
}
