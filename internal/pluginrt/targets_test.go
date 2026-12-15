package pluginrt

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func (e *env) addDockerPkg(version string, perms []manifest.Permission, scopes map[manifest.Permission]manifest.PermScope) string {
	e.t.Helper()
	m := testManifest("demo", func(m *manifest.Manifest) {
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
	e.addDockerPkg("1.0.0", []manifest.Permission{manifest.PermDockerControl, manifest.PermNetOutbound},
		map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart", "kill"}}})
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	err := e.m.Enable(plugin.EnableRequest{ID: "demo", Actor: "root", Via: "cli",
		Accepted:      []manifest.Permission{manifest.PermDockerControl, manifest.PermNetOutbound},
		ConsentDigest: plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256),
		Targets:       map[manifest.Permission][]string{manifest.PermDockerControl: ts}})
	if err != nil {
		t.Fatal(err)
	}
}

func updateTo(t *testing.T, e *env, perms []manifest.Permission, scopes map[manifest.Permission]manifest.PermScope) plugin.Installed {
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
	grantable(t, manifest.PermDockerControl)
	enableWithTargets(t, e, "web-*", "db")
	rec := updateTo(t, e, []manifest.Permission{manifest.PermDockerControl, manifest.PermNetOutbound},
		map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart", "kill"}}})
	if rec.Version != "2.0.0" || rec.Pending != nil {
		t.Fatalf("not applied: %+v", rec)
	}
	if got := rec.GrantedScope.Perms[manifest.PermDockerControl]; !reflect.DeepEqual(got.Targets, []string{"web-*", "db"}) || !reflect.DeepEqual(got.Verbs, []string{"restart", "kill"}) {
		t.Fatalf("scope = %+v", got)
	}
}

func TestUpdateDroppingPermissionDropsTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, manifest.PermDockerControl)
	enableWithTargets(t, e, "web-1")
	rec := updateTo(t, e, []manifest.Permission{manifest.PermNetOutbound}, nil)
	if _, ok := rec.GrantedScope.Perms[manifest.PermDockerControl]; ok || rec.Version != "2.0.0" {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateRemovingVerbKeepsTargetsWithoutConsent(t *testing.T) {
	e := newEnv(t)
	grantable(t, manifest.PermDockerControl)
	enableWithTargets(t, e, "web-1")
	rec := updateTo(t, e, []manifest.Permission{manifest.PermDockerControl, manifest.PermNetOutbound},
		map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}}})
	got := rec.GrantedScope.Perms[manifest.PermDockerControl]
	if rec.Version != "2.0.0" || rec.Pending != nil || !reflect.DeepEqual(got, manifest.PermScope{Verbs: []string{"restart"}, Targets: []string{"web-1"}}) {
		t.Fatalf("rec = %+v", rec)
	}
}
