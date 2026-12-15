package pluginrt

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func (e *env) registered(id string) []manifest.Permission {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	return e.host.registered[id]
}

func TestUpdateNewPermissionsNeverGrantedByUpdateAlone(t *testing.T) {
	for _, via := range []string{"cli", "web", ""} {
		e := newEnv(t)
		e.installEnabled("demo", manifest.PermMetricsRead)
		e.addRegistryPackage("demo", "2.0.0", true, manifest.PermMetricsRead, manifest.PermFleetRead)
		if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: via}); err != nil {
			t.Fatal(err)
		}
		rec, _ := e.store.Load("demo")
		if rec.Version != "1.0.0" || len(rec.Granted) != 1 || rec.Granted[0] != manifest.PermMetricsRead || rec.Pending == nil {
			t.Fatalf("via %q: rec = %+v", via, rec)
		}
		if reg := e.registered("demo"); len(reg) != 1 || reg[0] != manifest.PermMetricsRead {
			t.Fatalf("via %q: running plugin was given %v", via, reg)
		}
	}
}

func TestUpdateAllNeverGrantsNewPermissions(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", manifest.PermMetricsRead)
	e.addRegistryPackage("demo", "2.0.0", true, manifest.PermMetricsRead, manifest.PermFleetRead)
	if _, err := e.m.Update(plugin.UpdateRequest{}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || len(rec.Granted) != 1 {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestInstallNewVersionNeedingPermissionsStaysPending(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", manifest.PermMetricsRead)
	e.addRegistryPackage("demo", "2.0.0", true, manifest.PermMetricsRead, manifest.PermFleetRead)
	res, err := e.m.Install(plugin.InstallRequest{Ref: "demo@2.0.0", Actor: "root", Via: "cli"})
	if err != nil || res.Updated || len(res.NewPermissions) != 1 || res.NewPermissions[0] != manifest.PermFleetRead {
		t.Fatalf("%+v %v", res, err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || len(rec.Granted) != 1 {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateOfDisabledPluginGrantsNothing(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", manifest.PermMetricsRead)
	if err := e.m.Disable("demo", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	e.addRegistryPackage("demo", "2.0.0", true, manifest.PermMetricsRead, manifest.PermFleetRead)
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.State == plugin.StateEnabled || len(rec.Granted) != 0 {
		t.Fatalf("rec = %+v", rec)
	}
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []manifest.Permission{manifest.PermMetricsRead}}); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("enable without the new permission: %v", err)
	}
}

func TestUpdateOfFailedPluginDoesNotKeepGrant(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", manifest.PermMetricsRead)
	rec, _ := e.store.Load("demo")
	rec.State = plugin.StateFailed
	if err := e.store.Save(rec); err != nil {
		t.Fatal(err)
	}
	e.addRegistryPackage("demo", "2.0.0", true, manifest.PermMetricsRead, manifest.PermFleetRead)
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ = e.store.Load("demo")
	if rec.State == plugin.StateEnabled || len(rec.Granted) != 0 {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestSameVersionPendingWithOtherContentIsRefused(t *testing.T) {
	e := newEnv(t)
	e.installCap("demo", capSpec{perms: []manifest.Permission{manifest.PermMetricsRead}})
	e.mustEnable("demo")
	e.installCap("demo", capSpec{version: "1.1.0", perms: []manifest.Permission{manifest.PermMetricsRead, manifest.PermDockerRead}})
	rec, _ := e.store.Load("demo")
	if rec.Pending == nil {
		t.Fatal("the update must wait for consent")
	}
	ref := e.addCap("demo", capSpec{version: "1.1.0", perms: []manifest.Permission{manifest.PermMetricsRead, manifest.PermDockerRead, manifest.PermAlertsRead}})
	if _, err := e.m.Install(plugin.InstallRequest{Ref: ref, Actor: "root", Via: "cli"}); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("a second package with the pending version must be refused: %v", err)
	}
	if after, _ := e.store.Load("demo"); after.Pending.PackageSHA256 != rec.Pending.PackageSHA256 {
		t.Fatal("the pending package was replaced")
	}
}
