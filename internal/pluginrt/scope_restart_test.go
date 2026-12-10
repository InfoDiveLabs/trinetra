package pluginrt

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestSetTargetsRestartsRunningPlugin(t *testing.T) {
	e := newEnv(t)
	grantable(t, manifest.PermDockerControl)
	saveRec(t, e, plugin.TrustVerified, manifest.PermDockerControl)
	tg := func(ts ...string) map[manifest.Permission][]string {
		return map[manifest.Permission][]string{manifest.PermDockerControl: ts}
	}
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []manifest.Permission{manifest.PermDockerControl}, Targets: tg("web-1")}); err != nil {
		t.Fatal(err)
	}
	starts, stops := len(e.sup.starts), len(e.sup.stops)
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("web-1", "db-*"), Actor: "root", Via: "web"}); err != nil {
		t.Fatal(err)
	}
	if len(e.sup.starts) != starts+1 || len(e.sup.stops) != stops+1 {
		t.Fatalf("not restarted: starts %d->%d stops %d->%d", starts, len(e.sup.starts), stops, len(e.sup.stops))
	}
	got := e.sup.starts[len(e.sup.starts)-1].rec.GrantedScope.Perms[manifest.PermDockerControl].Targets
	if !reflect.DeepEqual(got, []string{"web-1", "db-*"}) {
		t.Fatalf("restarted with %v", got)
	}
	if !e.sup.running["demo"] {
		t.Fatal("not running after the restart")
	}
	if !slices.Contains(e.auditActions(), "plugin.restart") {
		t.Errorf("no restart audit line: %v", e.auditActions())
	}
	starts = len(e.sup.starts)
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: tg("web-1", "db-*"), Actor: "root", Via: "web"}); err != nil || len(e.sup.starts) != starts {
		t.Errorf("unchanged targets restarted the plugin: %v", err)
	}
}

func TestSetTargetsRestartFailureMarksFailed(t *testing.T) {
	e := newEnv(t)
	grantable(t, manifest.PermDockerControl)
	saveRec(t, e, plugin.TrustVerified, manifest.PermDockerControl)
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Accepted: []manifest.Permission{manifest.PermDockerControl}, Targets: map[manifest.Permission][]string{manifest.PermDockerControl: {"web-1"}}}); err != nil {
		t.Fatal(err)
	}
	e.sup.failStart = errors.New("boom")
	if err := e.m.SetTargets(plugin.SetTargetsRequest{ID: "demo", Targets: map[manifest.Permission][]string{manifest.PermDockerControl: {"db"}}, Via: "cli"}); err == nil {
		t.Fatal("a failed restart reported success")
	}
	rec, _ := e.store.Load("demo")
	if rec.State != plugin.StateFailed || !reflect.DeepEqual(rec.GrantedScope.Perms[manifest.PermDockerControl].Targets, []string{"db"}) {
		t.Fatalf("%s %v", rec.State, rec.GrantedScope.Perms[manifest.PermDockerControl].Targets)
	}
}
