package pluginrt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	recentSection = manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "recent", Title: "Recent actions"}
	downStat      = manifest.SlotDecl{Slot: manifest.SlotDashboardStat, ID: "down", Title: "Checks down"}
	pingAction    = manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "ping", Title: "Ping"}
)

func slots15(slots ...manifest.SlotDecl) func(*manifest.Manifest) {
	return func(m *manifest.Manifest) {
		m.HostAPI = "^1.5"
		m.Contributes.Slots = slots
		m.Contributes.Actions = []manifest.ActionDecl{{ID: "ping", Label: "Ping", MinRole: manifest.RoleResponder}}
	}
}

func slots14(m *manifest.Manifest) {
	m.HostAPI = "^1.4"
	m.Contributes.Slots = []manifest.SlotDecl{recentSection}
}

func TestPlanUpdateHoldsOnNewPlacement(t *testing.T) {
	cur := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	cur.Granted = cur.Manifest.Permissions
	next := testManifest("demo", slots15(recentSection, downStat))
	if err := next.Validate(); err != nil {
		t.Fatal(err)
	}
	perms, places := PlanUpdate(cur, next)
	if len(perms) != 0 || !reflect.DeepEqual(places, manifest.Placements(next)) {
		t.Fatalf("perms %v places %q", perms, places)
	}
	cur.GrantedPlacements = manifest.Placements(next)
	if perms, places := PlanUpdate(cur, next); perms != nil || places != nil {
		t.Fatalf("all granted: %v %q", perms, places)
	}
	fewer := testManifest("demo", slots15(downStat))
	if perms, places := PlanUpdate(cur, fewer); perms != nil || places != nil {
		t.Fatalf("removal: %v %q", perms, places)
	}
	cur.State = plugin.StateEnabled
	if !needsConsent(cur, testManifest("demo", slots15(recentSection, downStat, pingAction)), cur.Trust) {
		t.Fatal("an added placement must wait for consent")
	}
}

func TestUpdateWithNewPlacementIsPending(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", slots14)
	before, _ := e.store.Load("demo")
	if before.State != plugin.StateEnabled || !reflect.DeepEqual(before.GrantedPlacements, []string{"section container recent"}) {
		t.Fatalf("1.4 install: %+v", before)
	}
	starts := len(e.sup.starts)
	e.addScopedPackage("demo", "1.1.0", slots15(recentSection, downStat))
	res, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"})
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	want := []string{"stat dashboard down"}
	if !res[0].Pending || len(res[0].NeedsConsent) != 0 || !reflect.DeepEqual(res[0].NeedsPlacements, want) {
		t.Fatalf("result %+v", res[0])
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || !reflect.DeepEqual(rec.Pending.NewPlacements, want) || len(e.sup.starts) != starts {
		t.Fatalf("rec %+v starts %d", rec, len(e.sup.starts))
	}
	p := rec.Pending
	stale := p.Manifest
	stale.Contributes.Slots = nil
	req := plugin.EnableRequest{ID: "demo", Actor: "root", Via: "web", Pending: true, Accepted: p.Manifest.Permissions,
		ConsentDigest: plugin.ConsentDigest(stale, stale.Permissions, p.PackageSHA256)}
	if err := e.m.Enable(req); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("digest without placements: %v", err)
	}
	req.ConsentDigest = ""
	if err := e.m.Enable(req); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("no digest: %v", err)
	}
	req.ConsentDigest = plugin.ConsentDigest(p.Manifest, p.Manifest.Permissions, p.PackageSHA256)
	if err := e.m.Enable(req); err != nil {
		t.Fatal(err)
	}
	rec, _ = e.store.Load("demo")
	if rec.Version != "1.1.0" || !reflect.DeepEqual(rec.GrantedPlacements, []string{"section container recent", "stat dashboard down"}) || !rec.PlacementGranted("stat dashboard down") {
		t.Fatalf("after consent %+v", rec)
	}

	e.addScopedPackage("demo", "1.2.0", slots15(downStat))
	if res, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"}); err != nil || res[0].Pending || res[0].Error != "" {
		t.Fatalf("removing a placement: %+v %v", res, err)
	}
	rec, _ = e.store.Load("demo")
	if rec.Version != "1.2.0" || !reflect.DeepEqual(rec.GrantedPlacements, []string{"stat dashboard down"}) {
		t.Fatalf("after removal %+v", rec)
	}
	if err := e.m.Disable("demo", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if rec, _ = e.store.Load("demo"); rec.GrantedPlacements != nil {
		t.Fatalf("disable keeps placements %q", rec.GrantedPlacements)
	}
}

func TestInstallResultReportsNewPlacements(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", slots15(downStat))
	e.addScopedPackage("demo", "1.1.0", slots15(downStat, recentSection))
	res, err := e.m.Install(plugin.InstallRequest{Ref: "demo@1.1.0", Actor: "root", Via: "cli"})
	if err != nil || !res.Pending || !reflect.DeepEqual(res.NewPlacements, []string{"section container recent"}) {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(strings.Join(e.auditActions(), " "), "plugin.update") {
		t.Fatal("no update audit")
	}
}

func TestPlanStepShowsAndDigestsPlacements(t *testing.T) {
	e := newEnv(t)
	e.addScopedPackage("demo", "1.0.0", slots15(recentSection, downStat))
	p, err := e.m.Plan("demo")
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	s := p.Steps[0]
	mf := testManifest("demo", func(m *manifest.Manifest) { m.Version = "1.0.0" }, slots15(recentSection, downStat))
	if !reflect.DeepEqual(s.Placements, []string{"Container details: Recent actions section", "Dashboard: Checks down tile"}) {
		t.Fatalf("placements %q", s.Placements)
	}
	if s.ConsentDigest == "" || s.ConsentDigest != plugin.ConsentDigest(mf, mf.Permissions, s.SHA256) {
		t.Fatalf("step digest %q does not cover the placements", s.ConsentDigest)
	}
	bare := mf
	bare.Contributes.Slots = nil
	if s.ConsentDigest == plugin.ConsentDigest(bare, bare.Permissions, s.SHA256) {
		t.Fatal("step digest ignores placements")
	}
}

func TestEnableRefusesInvalidManifestWithPlacements(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	rec.Manifest = testManifest("demo", slots15(manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "x", Title: "X", Action: "missing"}))
	req := plugin.EnableRequest{Accepted: rec.Manifest.Permissions, ConsentDigest: plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256)}
	if _, err := CheckEnable(rec, req, testPolicy, 1); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("err = %v", err)
	}
}

func TestFloorLoweringWithANewSectionNeedsConsent(t *testing.T) {
	cur := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	cur.Granted = cur.Manifest.Permissions
	cur.State = plugin.StateEnabled
	cur.Manifest.HostAPI = "^1.5"
	next := testManifest("demo", slots14)
	if err := next.Validate(); err != nil {
		t.Fatal(err)
	}
	_, places := PlanUpdate(cur, next)
	if !reflect.DeepEqual(places, []string{"section container recent"}) {
		t.Fatalf("places = %q", places)
	}
	if !needsConsent(cur, next, cur.Trust) {
		t.Error("a new section must wait for consent, whatever the floor")
	}
	if got := plugin.PlacementLabelsFor(next, places); len(got) != 1 || !strings.HasPrefix(got[0], "Container details: Recent actions") {
		t.Errorf("labels = %q", got)
	}
	if plugin.ConsentDigest(next, next.Permissions, "x") == plugin.ConsentDigest(withoutSlots(next), next.Permissions, "x") {
		t.Error("the digest does not cover the section")
	}
}

func withoutSlots(m manifest.Manifest) manifest.Manifest {
	m.Contributes.Slots = nil
	return m
}

func TestLegacyInstallKeepsItsSlotsWithoutReconsent(t *testing.T) {
	cur := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	cur.Granted = cur.Manifest.Permissions
	cur.State = plugin.StateEnabled
	same := testManifest("demo", slots14)
	cur.Manifest = same
	if _, places := PlanUpdate(cur, same); places != nil {
		t.Errorf("an unchanged slot set asks for consent: %q", places)
	}
	if needsConsent(cur, same, cur.Trust) {
		t.Error("an unchanged ^1.4 update needs no consent")
	}
	if !cur.PlacementGranted("section container recent") {
		t.Error("a pre-existing install lost its consent to its own sections")
	}
	extra := testManifest("demo", func(m *manifest.Manifest) {
		slots14(m)
		m.Contributes.Slots = append(m.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotHostSection, ID: "h", Title: "H"})
	})
	if _, places := PlanUpdate(cur, extra); !reflect.DeepEqual(places, []string{"section host h"}) {
		t.Errorf("an added section: %q", places)
	}
}

func TestLegacyInstallUpdatedTo15KeepsItsSections(t *testing.T) {
	cases := []struct {
		name    string
		next    []manifest.SlotDecl
		pending bool
		want    []string
	}{
		{"same placements", []manifest.SlotDecl{recentSection}, false, []string{"section container recent"}},
		{"more placements", []manifest.SlotDecl{recentSection, downStat}, true, []string{"stat dashboard down"}},
		{"fewer placements", nil, false, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.installScoped("demo", slots14)
			rec, _ := e.store.Load("demo")
			rec.GrantedPlacements = nil
			if err := e.store.Save(rec); err != nil {
				t.Fatal(err)
			}
			e.addScopedPackage("demo", "1.1.0", slots15(c.next...))
			res, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"})
			if err != nil || len(res) != 1 || res[0].Error != "" {
				t.Fatalf("%+v %v", res, err)
			}
			if res[0].Pending != c.pending {
				t.Fatalf("pending %v want %v: %+v", res[0].Pending, c.pending, res[0])
			}
			rec, _ = e.store.Load("demo")
			if c.pending {
				if !reflect.DeepEqual(res[0].NeedsPlacements, c.want) || rec.Version != "1.0.0" {
					t.Fatalf("needs %q rec %s", res[0].NeedsPlacements, rec.Version)
				}
				return
			}
			if rec.Version != "1.1.0" {
				t.Fatalf("version %s", rec.Version)
			}
			if got := rec.ConsentedPlacements(); len(got) != len(c.want) || (len(c.want) > 0 && !reflect.DeepEqual(got, c.want)) {
				t.Fatalf("consented %q want %q", got, c.want)
			}
			for _, l := range c.want {
				if !rec.PlacementGranted(l) {
					t.Fatalf("%s lost", l)
				}
			}
		})
	}
}
