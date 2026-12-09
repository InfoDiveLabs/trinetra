package pluginrt

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func (e *env) registered(id string) []plugin.Permission {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	return e.host.registered[id]
}

func TestUpdateNewPermissionsNeverGrantedByUpdateAlone(t *testing.T) {
	for _, via := range []string{"cli", "web", ""} {
		e := newEnv(t)
		e.installEnabled("demo", plugin.PermMetricsRead)
		e.addRegistryPackage("demo", "2.0.0", true, plugin.PermMetricsRead, plugin.PermFleetRead)
		if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: via}); err != nil {
			t.Fatal(err)
		}
		rec, _ := e.store.Load("demo")
		if rec.Version != "1.0.0" || len(rec.Granted) != 1 || rec.Granted[0] != plugin.PermMetricsRead || rec.Pending == nil {
			t.Fatalf("via %q: rec = %+v", via, rec)
		}
		if reg := e.registered("demo"); len(reg) != 1 || reg[0] != plugin.PermMetricsRead {
			t.Fatalf("via %q: running plugin was given %v", via, reg)
		}
	}
}

func TestUpdateAllNeverGrantsNewPermissions(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", plugin.PermMetricsRead)
	e.addRegistryPackage("demo", "2.0.0", true, plugin.PermMetricsRead, plugin.PermFleetRead)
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
	e.installEnabled("demo", plugin.PermMetricsRead)
	e.addRegistryPackage("demo", "2.0.0", true, plugin.PermMetricsRead, plugin.PermFleetRead)
	res, err := e.m.Install(plugin.InstallRequest{Ref: "demo@2.0.0", Actor: "root", Via: "cli"})
	if err != nil || res.Updated || len(res.NewPermissions) != 1 || res.NewPermissions[0] != plugin.PermFleetRead {
		t.Fatalf("%+v %v", res, err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || len(rec.Granted) != 1 {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateOfDisabledPluginGrantsNothing(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", plugin.PermMetricsRead)
	if err := e.m.Disable("demo", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	e.addRegistryPackage("demo", "2.0.0", true, plugin.PermMetricsRead, plugin.PermFleetRead)
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.State == plugin.StateEnabled || len(rec.Granted) != 0 {
		t.Fatalf("rec = %+v", rec)
	}
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []plugin.Permission{plugin.PermMetricsRead}}); !errors.Is(err, plugin.ErrConsentRequired) {
		t.Fatalf("enable without the new permission: %v", err)
	}
}

func TestUpdateOfFailedPluginDoesNotKeepGrant(t *testing.T) {
	e := newEnv(t)
	e.installEnabled("demo", plugin.PermMetricsRead)
	rec, _ := e.store.Load("demo")
	rec.State = plugin.StateFailed
	if err := e.store.Save(rec); err != nil {
		t.Fatal(err)
	}
	e.addRegistryPackage("demo", "2.0.0", true, plugin.PermMetricsRead, plugin.PermFleetRead)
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
	e.installCap("demo", capSpec{perms: []plugin.Permission{plugin.PermMetricsRead}})
	e.mustEnable("demo")
	e.installCap("demo", capSpec{version: "1.1.0", perms: []plugin.Permission{plugin.PermMetricsRead, plugin.PermDockerRead}})
	rec, _ := e.store.Load("demo")
	if rec.Pending == nil {
		t.Fatal("the update must wait for consent")
	}
	ref := e.addCap("demo", capSpec{version: "1.1.0", perms: []plugin.Permission{plugin.PermMetricsRead, plugin.PermDockerRead, plugin.PermAlertsRead}})
	if _, err := e.m.Install(plugin.InstallRequest{Ref: ref, Actor: "root", Via: "cli"}); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("a second package with the pending version must be refused: %v", err)
	}
	if after, _ := e.store.Load("demo"); after.Pending.PackageSHA256 != rec.Pending.PackageSHA256 {
		t.Fatal("the pending package was replaced")
	}
}
