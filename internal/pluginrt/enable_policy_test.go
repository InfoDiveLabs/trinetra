package pluginrt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

var testPolicy = EnablePolicy{AllowUnverified: true, UnverifiedMaxRisk: plugin.TierHigh}

func grantable(t *testing.T, ps ...plugin.Permission) {
	t.Helper()
	old := plugin.Permissions
	plugin.Permissions = append(append([]plugin.Permission(nil), old...), ps...)
	t.Cleanup(func() { plugin.Permissions = old })
}

func accepting(rec plugin.Installed) plugin.EnableRequest {
	return plugin.EnableRequest{Accepted: rec.Manifest.Permissions, AcknowledgedRisk: true, TypedID: rec.ID}
}

func TestUnverifiedCappedAtHigh(t *testing.T) {
	rec := recWith(plugin.TrustUnverified, plugin.PermDockerControl, plugin.PermHostPower)
	_, err := CheckEnable(rec, accepting(rec), testPolicy, 1)
	want := "demo is unverified and asks for host.power (critical); this host grants unverified plugins at most high (plugins.unverified_max_risk)"
	if !errors.Is(err, plugin.ErrRiskCapped) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v", err)
	}
	pol := testPolicy
	pol.UnverifiedMaxRisk = plugin.TierCritical
	if _, err := CheckEnable(rec, accepting(rec), pol, 1); err != nil {
		t.Fatal(err)
	}
}

func TestUnverifiedHighNeedsTypedID(t *testing.T) {
	rec := recWith(plugin.TrustUnverified, plugin.PermDockerControl)
	for _, typed := range []string{"", "other", "DEMO"} {
		req := accepting(rec)
		req.TypedID = typed
		if _, err := CheckEnable(rec, req, testPolicy, 1); !errors.Is(err, plugin.ErrConsentRequired) || !strings.Contains(err.Error(), `type the plugin id "demo" to confirm`) {
			t.Fatalf("typed %q: %v", typed, err)
		}
	}
	if _, err := CheckEnable(rec, accepting(rec), testPolicy, 1); err != nil {
		t.Fatal(err)
	}
	ver := recWith(plugin.TrustVerified, plugin.PermDockerControl)
	if _, err := CheckEnable(ver, plugin.EnableRequest{Accepted: ver.Manifest.Permissions}, testPolicy, 1); err != nil {
		t.Fatalf("verified needs no typed id: %v", err)
	}
}

func TestUnverifiedMediumNeedsNoTypedID(t *testing.T) {
	rec := recWith(plugin.TrustUnverified, plugin.PermNetOutbound)
	req := accepting(rec)
	req.TypedID = ""
	if _, err := CheckEnable(rec, req, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}

func TestPushedHighRefusedByDefault(t *testing.T) {
	rec := recWith(plugin.TrustVerified, plugin.PermDockerControl)
	req := plugin.EnableRequest{Accepted: rec.Manifest.Permissions, Via: "fleet:m1"}
	_, err := CheckEnable(rec, req, testPolicy, 1)
	if !errors.Is(err, plugin.ErrPushedControl) || !strings.Contains(err.Error(), "this node does not accept pushed plugins that can change the host (plugins.accept_pushed_control is false)") {
		t.Fatalf("err = %v", err)
	}
	pol := testPolicy
	pol.AcceptPushedControl = true
	if _, err := CheckEnable(rec, req, pol, 1); err != nil {
		t.Fatal(err)
	}
	req.Via = "web"
	if _, err := CheckEnable(rec, req, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}

func TestPushedMediumStillAccepted(t *testing.T) {
	rec := recWith(plugin.TrustVerified, plugin.PermNetOutbound)
	if _, err := CheckEnable(rec, plugin.EnableRequest{Accepted: rec.Manifest.Permissions, Via: "fleet:m1"}, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}

func TestPendingUpdateAddingHighIsGated(t *testing.T) {
	rec := recWith(plugin.TrustVerified, plugin.PermNetOutbound)
	next := testManifest("demo", func(m *plugin.Manifest) {
		m.Version = "2.0.0"
		m.Permissions = []plugin.Permission{plugin.PermNetOutbound, plugin.PermDockerControl}
	})
	rec.Pending = &plugin.PendingUpdate{Version: "2.0.0", Manifest: next, Trust: plugin.TrustVerified}
	req := plugin.EnableRequest{Pending: true, Accepted: next.Permissions, Via: "fleet:m1"}
	if _, err := CheckEnable(rec, req, testPolicy, 1); !errors.Is(err, plugin.ErrPushedControl) {
		t.Fatalf("err = %v", err)
	}
}

func TestEnableRecordsTargets(t *testing.T) {
	rec := recWith(plugin.TrustVerified, plugin.PermDockerControl)
	rec.Manifest.PermScopes = map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}}}
	req := plugin.EnableRequest{Accepted: rec.Manifest.Permissions, ConsentDigest: plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, ""), Targets: map[plugin.Permission][]string{plugin.PermDockerControl: {"web-*", "db"}}}
	c, err := CheckEnable(rec, req, testPolicy, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := plugin.PermScope{Verbs: []string{"restart"}, Targets: []string{"web-*", "db"}}
	if got := c.Scope.Perms[plugin.PermDockerControl]; !reflect.DeepEqual(got, want) {
		t.Fatalf("scope = %+v", got)
	}
}

func TestEnableRefusesBadTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	saveRec(t, e, plugin.TrustVerified, plugin.PermDockerControl, plugin.PermNetOutbound)
	for name, tg := range map[string]map[plugin.Permission][]string{
		"no target kind": {plugin.PermNetOutbound: {"x"}},
		"grammar":        {plugin.PermDockerControl: {"web 1"}},
		"not requested":  {plugin.PermHostPower: {"x"}},
	} {
		err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound}, Targets: tg})
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		rec, _ := e.store.Load("demo")
		if rec.State == plugin.StateEnabled || len(rec.Granted) > 0 || len(rec.Consents) > 0 {
			t.Fatalf("%s: stored %+v", name, rec)
		}
	}
}

func saveRec(t *testing.T, e *env, trust plugin.Trust, perms ...plugin.Permission) {
	t.Helper()
	rec := plugin.Installed{ID: "demo", Version: "1.0.0", Trust: trust, State: plugin.StateInstalled,
		Manifest: testManifest("demo", func(m *plugin.Manifest) { m.Permissions = perms; m.HostAPI = "^1.3" })}
	if err := e.store.Save(rec); err != nil {
		t.Fatal(err)
	}
}

func TestSetTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	saveRec(t, e, plugin.TrustVerified, plugin.PermDockerControl)
	tg := func(ts ...string) map[plugin.Permission][]string {
		return map[plugin.Permission][]string{plugin.PermDockerControl: ts}
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("a")}); err == nil {
		t.Fatal("set on a plugin with no grant")
	}
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []plugin.Permission{plugin.PermDockerControl}, Targets: tg("web-1")}); err != nil {
		t.Fatal(err)
	}
	targets := func() []string {
		rec, _ := e.store.Load("demo")
		return rec.GrantedScope.Perms[plugin.PermDockerControl].Targets
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("web-1", "db-*"), Actor: "root", Via: "web"}); err != nil || !reflect.DeepEqual(targets(), []string{"web-1", "db-*"}) {
		t.Fatalf("widen: %v %v", err, targets())
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("web-1"), Actor: "root", Via: "web"}); err != nil || !reflect.DeepEqual(targets(), []string{"web-1"}) {
		t.Fatalf("narrow: %v %v", err, targets())
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("-rf"), Via: "web"}); err == nil || !reflect.DeepEqual(targets(), []string{"web-1"}) {
		t.Fatalf("bad target: %v %v", err, targets())
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("x"), Via: "fleet:m1"}); err == nil || !reflect.DeepEqual(targets(), []string{"web-1"}) {
		t.Fatalf("fleet via: %v %v", err, targets())
	}
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "ghost", Targets: tg("x"), Via: "web"}); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	n := 0
	for _, a := range e.auditActions() {
		if a == "plugin.scope" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("plugin.scope audits = %d, want 2", n)
	}
}

func TestDevSessionNotRiskCapped(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl, plugin.PermHostPower)
	dir := devDir(t, nil, func(m *plugin.Manifest) {
		m.HostAPI = "^1.3"
		m.Provides, m.Contracts = nil, nil
		m.Permissions = []plugin.Permission{plugin.PermDockerControl, plugin.PermHostPower}
		m.PermScopes = map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}}, plugin.PermHostPower: {Verbs: []string{"reboot"}}}
	})
	req := plugin.DevRequest{Dir: dir, Actor: "root", Accepted: []plugin.Permission{plugin.PermDockerControl, plugin.PermHostPower},
		Targets: map[plugin.Permission][]string{plugin.PermDockerControl: {"web-1"}}}
	if _, err := e.m.DevAttach(req); err != nil {
		t.Fatal(err)
	}
	s, _ := e.m.devSession("prov")
	if got := s.rec.GrantedScope.Perms[plugin.PermDockerControl].Targets; !reflect.DeepEqual(got, []string{"web-1"}) {
		t.Fatalf("targets = %v", got)
	}
}
