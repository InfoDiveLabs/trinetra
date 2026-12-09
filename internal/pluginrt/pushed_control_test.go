package pluginrt

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

var (
	dockerScope = map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}}}
)

func (e *env) acceptPushed(v bool) {
	e.m.d.Policy = func() EnablePolicy {
		return EnablePolicy{AllowUnverified: true, UnverifiedMaxRisk: plugin.TierHigh, AcceptPushedControl: v}
	}
}

func (e *env) digestOf(id string) string {
	rec, _ := e.store.Load(id)
	return plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256)
}

func (e *env) enableLocal(perms []plugin.Permission, targets map[plugin.Permission][]string) {
	e.t.Helper()
	err := e.m.Enable(plugin.EnableRequest{ID: "demo", Actor: "root", Via: "web", Accepted: perms, ConsentDigest: e.digestOf("demo"), Targets: targets})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestPushedUpdateOfEnabledControlPluginRefusedBeforeSwap(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	e.addDockerPkg("1.0.0", []plugin.Permission{plugin.PermDockerControl}, dockerScope)
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	e.enableLocal([]plugin.Permission{plugin.PermDockerControl}, nil)
	before, _ := e.store.Load("demo")
	starts, stops := len(e.sup.starts), len(e.sup.stops)
	e.addDockerPkg("2.0.0", []plugin.Permission{plugin.PermDockerControl}, dockerScope)
	e.acceptPushed(false)
	_, err := e.m.Install(plugin.InstallRequest{Ref: "demo@2.0.0", Actor: "fleet", Via: "fleet:m1", Consent: &plugin.ConsentRecord{Via: "fleet:m1"}})
	if !errors.Is(err, plugin.ErrPushedControl) {
		t.Fatalf("err = %v", err)
	}
	after, _ := e.store.Load("demo")
	if after.Version != before.Version || after.PackageSHA256 != before.PackageSHA256 || after.Pending != nil || len(e.sup.starts) != starts || len(e.sup.stops) != stops {
		t.Fatalf("swapped: %+v starts %d stops %d", after, len(e.sup.starts), len(e.sup.stops))
	}
}

func TestFleetInstallWithConsentUnverifiedHigh(t *testing.T) {
	for _, accept := range []bool{false, true} {
		e := newEnv(t)
		grantable(t, plugin.PermDockerControl)
		e.acceptPushed(accept)
		m := testManifest("demo", func(m *plugin.Manifest) {
			m.HostAPI, m.Permissions, m.PermScopes = "^1.3", []plugin.Permission{plugin.PermDockerControl}, dockerScope
		})
		raw := buildPackage(t, packageFiles(t, m, false))
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		consent := plugin.ConsentRecord{Via: "fleet:m1", Unverified: true, Permissions: m.Permissions, Digest: plugin.ConsentDigest(m, m.Permissions, sha),
			Scope: plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Targets: []string{"web-*"}}}}}
		_, err := e.m.Install(plugin.InstallRequest{Ref: writeTar(t, raw), Actor: "fleet", Via: "fleet:m1", ExpectSHA256: sha, Consent: &consent})
		rec, _ := e.store.Load("demo")
		if !accept {
			if !errors.Is(err, plugin.ErrPushedControl) || rec.State == plugin.StateEnabled || len(rec.Granted) > 0 {
				t.Fatalf("refused case: %v %+v", err, rec)
			}
			continue
		}
		want := plugin.PermScope{Verbs: []string{"restart"}, Targets: []string{"web-*"}}
		if err != nil || rec.State != plugin.StateEnabled || !reflect.DeepEqual(rec.GrantedScope.Perms[plugin.PermDockerControl], want) {
			t.Fatalf("accepted case: %v %+v", err, rec)
		}
	}
}

func TestPendingUpdateAddingHighIsGated(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	e.addDockerPkg("1.0.0", []plugin.Permission{plugin.PermNetOutbound}, nil)
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	e.enableLocal([]plugin.Permission{plugin.PermNetOutbound}, nil)
	e.addDockerPkg("2.0.0", []plugin.Permission{plugin.PermNetOutbound, plugin.PermDockerControl}, dockerScope)
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "web"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Pending == nil || rec.Version != "1.0.0" {
		t.Fatalf("not staged: %+v", rec)
	}
	req := plugin.EnableRequest{ID: "demo", Pending: true, Via: "fleet:m1", Accepted: rec.Pending.Manifest.Permissions,
		ConsentDigest: plugin.ConsentDigest(rec.Pending.Manifest, rec.Pending.Manifest.Permissions, rec.Pending.PackageSHA256)}
	e.acceptPushed(false)
	if err := e.m.Enable(req); !errors.Is(err, plugin.ErrPushedControl) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := e.store.Load("demo"); got.Version != "1.0.0" || got.Pending == nil {
		t.Fatalf("changed on refusal: %+v", got)
	}
	e.acceptPushed(true)
	if err := e.m.Enable(req); err != nil {
		t.Fatal(err)
	}
}

func TestEnableRecordsTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	e.addDockerPkg("1.0.0", []plugin.Permission{plugin.PermDockerControl}, dockerScope)
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	e.enableLocal([]plugin.Permission{plugin.PermDockerControl}, map[plugin.Permission][]string{plugin.PermDockerControl: {"web-*", "db"}})
	rec, _ := e.store.Load("demo")
	want := plugin.PermScope{Verbs: []string{"restart"}, Targets: []string{"web-*", "db"}}
	last := rec.Consents[len(rec.Consents)-1]
	if got := rec.GrantedScope.Perms[plugin.PermDockerControl]; !reflect.DeepEqual(got, want) || !reflect.DeepEqual(last.Scope, rec.GrantedScope) {
		t.Fatalf("granted %+v, last consent %+v", rec.GrantedScope, last.Scope)
	}
}

func TestPushedUpdateKeepsChildTargets(t *testing.T) {
	cases := []struct {
		name   string
		perm   plugin.Permission
		scopes map[plugin.Permission]plugin.PermScope
		accept bool
		local  string
		pushed string
	}{
		{"high", plugin.PermDockerControl, dockerScope, true, "web-1", "other"},
		{"medium files.usage", plugin.PermFilesUsage, nil, false, "/var/lib", "/srv/data"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			grantable(t, c.perm)
			e.acceptPushed(c.accept)
			perms := []plugin.Permission{c.perm}
			e.addDockerPkg("1.0.0", perms, c.scopes)
			if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
				t.Fatal(err)
			}
			e.enableLocal(perms, map[plugin.Permission][]string{c.perm: {c.local}})
			digest := e.addDockerPkg("2.0.0", perms, c.scopes)
			consent := plugin.ConsentRecord{Via: "fleet:m1", Permissions: perms, Digest: digest,
				Scope: plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{c.perm: {Targets: []string{c.pushed}}}}}
			if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo@2.0.0", Actor: "fleet", Via: "fleet:m1", Consent: &consent}); err != nil {
				t.Fatal(err)
			}
			rec, _ := e.store.Load("demo")
			if got := rec.GrantedScope.Perms[c.perm].Targets; rec.Version != "2.0.0" || !reflect.DeepEqual(got, []string{c.local}) {
				t.Fatalf("version %s targets %v", rec.Version, got)
			}
		})
	}
}

func TestSetTargetsEmptyIsNoop(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	e.addDockerPkg("1.0.0", []plugin.Permission{plugin.PermDockerControl}, dockerScope)
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	e.enableLocal([]plugin.Permission{plugin.PermDockerControl}, nil)
	n := len(e.auditActions())
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Via: "web"}); err != nil || len(e.auditActions()) != n {
		t.Fatalf("err %v audits %d -> %d", err, n, len(e.auditActions()))
	}
}

func TestLocalInstallWithConsentNeedsTypedIDForUnverifiedHigh(t *testing.T) {
	for _, typed := range []string{"", "demo"} {
		e := newEnv(t)
		grantable(t, plugin.PermDockerControl)
		m := testManifest("demo", func(m *plugin.Manifest) {
			m.HostAPI, m.Permissions, m.PermScopes = "^1.3", []plugin.Permission{plugin.PermDockerControl}, dockerScope
		})
		raw := buildPackage(t, packageFiles(t, m, false))
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		consent := plugin.ConsentRecord{Unverified: true, Permissions: m.Permissions, Digest: plugin.ConsentDigest(m, m.Permissions, sha)}
		_, err := e.m.Install(plugin.InstallRequest{Ref: writeTar(t, raw), Actor: "root", Via: "cli", ExpectSHA256: sha, Consent: &consent, TypedID: typed})
		rec, _ := e.store.Load("demo")
		if typed == "" {
			if !errors.Is(err, plugin.ErrConsentRequired) || rec.State == plugin.StateEnabled {
				t.Fatalf("without typed id: %v %+v", err, rec)
			}
			continue
		}
		if err != nil || rec.State != plugin.StateEnabled {
			t.Fatalf("with typed id: %v %+v", err, rec)
		}
	}
}
