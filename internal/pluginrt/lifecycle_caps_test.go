package pluginrt

import (
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestEnableWithoutRequiresIgnoresUnreadableBindings(t *testing.T) {
	e := newEnv(t)
	e.installCap("plain", capSpec{signed: true})
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(e.m.d)
	if err := m2.Enable(plugin.EnableRequest{ID: "plain", Actor: "root", Via: "cli", Accepted: testManifest("plain").Permissions, AcknowledgedRisk: true}); err != nil {
		t.Fatal(err)
	}
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if err := m2.Enable(plugin.EnableRequest{ID: "slo", Actor: "root", Via: "cli", Accepted: testManifest("slo").Permissions, AcknowledgedRisk: true}); err == nil {
		t.Fatal("plugin with requires enabled over unreadable bindings")
	}
}

func TestQuarantinedBindingsAreAudited(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.WriteFile(p, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	NewManager(e.m.d)
	var found bool
	for _, a := range e.auditDetails("plugin.unbind") {
		found = found || strings.Contains(a, "bindings.json.corrupt-")
	}
	if !found {
		t.Fatal(e.auditActions())
	}
}

func (e *env) consumersOn(up string, extra ...string) {
	e.t.Helper()
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	for _, c := range append([]string{"slo"}, extra...) {
		e.installCap(c, capSpec{requires: reqChecks(""), signed: true})
		e.mustEnable(c)
	}
}

func TestRemoveGuard(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up", "digest")
	err := e.m.Remove("up", "root", "cli")
	if err == nil || err.Error() != "plugin: removal blocked: up provides checks@1 to: digest, slo; uninstall them first or use --force" {
		t.Fatal(err)
	}
	if _, err := e.store.Load("up"); err != nil {
		t.Fatal("provider was removed")
	}
}

func TestRemoveForceDisablesDependents(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up", "digest")
	got, err := e.m.RemoveForce("up", "root", "cli")
	if err != nil || !slices.Equal(got, []string{"digest", "slo"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := e.store.Load("up"); err == nil {
		t.Fatal("provider still installed")
	}
	for _, id := range got {
		if rec, _ := e.store.Load(id); rec.State == plugin.StateEnabled {
			t.Fatalf("%s still enabled", id)
		}
	}
	d := e.auditDetails("plugin.disable")
	if !slices.Contains(d, "forced by removal of up") {
		t.Fatal(d)
	}
}

func TestRemoveRefusedWhenOnlyCommunityProviderRemains(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up")
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.m.Remove("up", "root", "cli"); err == nil {
		t.Fatal("removed the only verified provider")
	}
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up2")
	if err := e.m.Remove("up", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.Provider != "up2" {
		t.Fatalf("%+v", got)
	}
}

func TestRemoveUnreadableBindingsRefusedForProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	if err := os.Mkdir(filepath.Join(e.store.root(), "bindings.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(e.m.d)
	if err := m2.Remove("up", "root", "cli"); err == nil {
		t.Fatal("removed a provider without readable bindings")
	}
}

func TestUpdateAddingRequiresIsPending(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{signed: true})
	e.mustEnable("slo")
	e.installCap("slo", capSpec{signed: true, version: "1.1.0", requires: reqChecks("")})
	rec, _ := e.store.Load("slo")
	if rec.Version != "1.0.0" || rec.Pending == nil || !slices.Equal(rec.Pending.NewRequires, []string{"checks@1"}) {
		t.Fatalf("%+v", rec)
	}
}

func TestUpdateAddingProvidesIsPending(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", capSpec{signed: true})
	e.mustEnable("up")
	e.installCap("up", capSpec{provides: "checks@1", signed: true, version: "1.1.0"})
	rec, _ := e.store.Load("up")
	if rec.Pending == nil || !slices.Equal(rec.Pending.NewProvides, []string{"checks@1"}) {
		t.Fatalf("%+v", rec)
	}
}

func TestUpdateRemovingProvidesIsPending(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up")
	e.installCap("up", capSpec{signed: true, version: "1.1.0"})
	rec, _ := e.store.Load("up")
	if rec.Version != "1.0.0" || rec.Pending == nil || !slices.Equal(rec.Pending.RemovedProvides, []string{"checks@1"}) ||
		!slices.Equal(rec.Pending.Affected, []string{"slo"}) {
		t.Fatalf("%+v", rec.Pending)
	}
}

func TestDisabledProviderUpdateRemovingProvidesIsPending(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up")
	if err := e.m.Disable("up", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	e.installCap("up", capSpec{signed: true, version: "1.1.0"})
	rec, _ := e.store.Load("up")
	if rec.Version != "1.0.0" || rec.Pending == nil || !slices.Equal(rec.Pending.Affected, []string{"slo"}) {
		t.Fatalf("%+v %+v", rec.Version, rec.Pending)
	}
}

func TestConsentLines(t *testing.T) {
	m := manifest.Manifest{ID: "slo", Permissions: []manifest.Permission{manifest.PermMetricsRead},
		Requires: []manifest.Requirement{{Capability: "checks@1"}, {Capability: "inv@1", Optional: true}}, Provides: []string{"slo-out@1"}}
	bound := map[string]capability.Bound{
		"checks@1": {Provider: "up", Contract: capability.Contract{Title: "Service checks", Description: "reads check results",
			Services: []capability.ServiceDecl{{Method: "list"}}}},
		"inv@1":     {Provider: "inv", Contract: capability.Contract{Title: "Inventory", RequiresPermissions: []manifest.Permission{manifest.PermDockerRead, manifest.PermMetricsRead}}},
		"slo-out@1": {Provider: "slo", Contract: capability.Contract{Title: "SLO status"}},
	}
	got := ConsentLines(m, bound, func(id string) string { return map[string]string{"up": "Uptime", "inv": "Inventory plugin"}[id] })
	want := []string{
		"Uses Service checks from Uptime: reads check results; can call: list",
		"Uses Inventory from Inventory plugin",
		"Provides SLO status to other plugins you approve",
		"docker.read — needed to use Inventory",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestStatusCarriesConsentNotes(t *testing.T) {
	e := newEnv(t)
	e.consumersOn("up")
	st, err := e.m.Get("slo")
	if err != nil || len(st.ConsentNotes) != 1 || !strings.Contains(st.ConsentNotes[0], "Uses Checks from") {
		t.Fatalf("%q %v", st.ConsentNotes, err)
	}
}

func TestRemoveForceDisablesOnlyDirectConsumers(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("mid", capSpec{provides: "other-cap@1", src: namedContract("other-cap@1"), requires: reqChecks(""), signed: true})
	e.mustEnable("mid")
	e.installCap("top", namedCap("", "other-cap@1"))
	e.mustEnable("top")
	got, err := e.m.RemoveForce("up", "root", "cli")
	if err != nil || !slices.Equal(got, []string{"mid"}) {
		t.Fatalf("%v %v", got, err)
	}
	if rec, _ := e.store.Load("top"); rec.State != plugin.StateEnabled {
		t.Fatalf("top = %s", rec.State)
	}
}

func TestRemoveForceRestoresConsumersWhenRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	e := newEnv(t)
	e.consumersOn("up")
	root := filepath.Join(e.store.root(), "up")
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if _, err := e.m.RemoveForce("up", "root", "cli"); err == nil {
		t.Fatal("removal succeeded")
	}
	_ = os.Chmod(root, 0o700)
	if rec, _ := e.store.Load("slo"); rec.State != plugin.StateEnabled {
		t.Fatalf("slo = %s", rec.State)
	}
	if !slices.Contains(e.auditDetails("plugin.enable"), "restored after failed removal of up") {
		t.Fatal(e.auditDetails("plugin.enable"))
	}
}

func TestRestoreAuditsConsumerThatCannotBeLoaded(t *testing.T) {
	e := newEnv(t)
	e.restoreFor("ghost")
	found := false
	for _, d := range e.auditDetails("plugin.failed") {
		found = found || strings.Contains(d, "ghost")
	}
	if !found {
		t.Fatal(e.auditDetails("plugin.failed"))
	}
}

func (e *env) restoreFor(id string) { e.m.restoreConsumers([]string{id}, "up", "root", "cli") }

func TestBrokenProviderUpdateIsNotPending(t *testing.T) {
	for _, st := range []plugin.State{plugin.StateRevoked, plugin.StateIncompatible} {
		e := newEnv(t)
		e.consumersOn("up")
		rec, _ := e.store.Load("up")
		rec.State, rec.Reason = st, "test"
		if err := e.store.Save(rec); err != nil {
			t.Fatal(err)
		}
		e.installCap("up", capSpec{signed: true, version: "1.1.0"})
		rec, _ = e.store.Load("up")
		if rec.Version != "1.1.0" || rec.Pending != nil || rec.State != plugin.StateInstalled {
			t.Fatalf("%s: %s %s %+v", st, rec.Version, rec.State, rec.Pending)
		}
	}
}
