package pluginrt

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func (e *env) addDockerPkg(version string, perms []plugin.Permission, scopes map[plugin.Permission]plugin.PermScope) string {
	e.t.Helper()
	m := testManifest("demo", func(m *plugin.Manifest) {
		m.Version, m.HostAPI, m.Permissions, m.PermScopes = version, "^1.3", perms, scopes
	})
	url := "https://reg.example/demo-" + version + ".tgz"
	e.pkgs[url] = buildPackage(e.t, packageFiles(e.t, m, true))
	e.reg.latest["demo"] = version
	sum := sha256.Sum256(e.pkgs[url])
	return plugin.ConsentDigest(m, perms, hex.EncodeToString(sum[:]))
}

func enableWithTargets(t *testing.T, e *env, ts ...string) {
	t.Helper()
	e.addDockerPkg("1.0.0", []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound},
		map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart", "kill"}}})
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	err := e.m.Enable(plugin.EnableRequest{ID: "demo", Actor: "root", Via: "cli",
		Accepted:      []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound},
		ConsentDigest: plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256),
		Targets:       map[plugin.Permission][]string{plugin.PermDockerControl: ts}})
	if err != nil {
		t.Fatal(err)
	}
}

func updateTo(t *testing.T, e *env, perms []plugin.Permission, scopes map[plugin.Permission]plugin.PermScope) plugin.Installed {
	t.Helper()
	e.addDockerPkg("2.0.0", perms, scopes)
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	return rec
}

func TestUpdateKeepsTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	enableWithTargets(t, e, "web-*", "db")
	rec := updateTo(t, e, []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound},
		map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart", "kill"}}})
	if rec.Version != "2.0.0" || rec.Pending != nil {
		t.Fatalf("not applied: %+v", rec)
	}
	if got := rec.GrantedScope.Perms[plugin.PermDockerControl]; !reflect.DeepEqual(got.Targets, []string{"web-*", "db"}) || !reflect.DeepEqual(got.Verbs, []string{"restart", "kill"}) {
		t.Fatalf("scope = %+v", got)
	}
}

func TestUpdateDroppingPermissionDropsTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	enableWithTargets(t, e, "web-1")
	rec := updateTo(t, e, []plugin.Permission{plugin.PermNetOutbound}, nil)
	if _, ok := rec.GrantedScope.Perms[plugin.PermDockerControl]; ok || rec.Version != "2.0.0" {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateRemovingVerbKeepsTargetsWithoutConsent(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	enableWithTargets(t, e, "web-1")
	rec := updateTo(t, e, []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound},
		map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}}})
	got := rec.GrantedScope.Perms[plugin.PermDockerControl]
	if rec.Version != "2.0.0" || rec.Pending != nil || !reflect.DeepEqual(got, plugin.PermScope{Verbs: []string{"restart"}, Targets: []string{"web-1"}}) {
		t.Fatalf("rec = %+v", rec)
	}
}
