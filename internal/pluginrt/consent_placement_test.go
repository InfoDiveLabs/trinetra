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
	if before.State != plugin.StateEnabled || before.GrantedPlacements != nil {
		t.Fatalf("1.4 install: %+v", before)
	}
	starts := len(e.sup.starts)
	e.addScopedPackage("demo", "1.1.0", slots15(recentSection, downStat))
	res, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"})
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	want := []string{"section container recent", "stat dashboard down"}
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
	if rec.Version != "1.1.0" || !reflect.DeepEqual(rec.GrantedPlacements, want) || !rec.PlacementGranted("stat dashboard down") {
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
