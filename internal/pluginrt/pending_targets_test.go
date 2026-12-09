package pluginrt

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestLocalPendingConsentKeepsTargets(t *testing.T) {
	e := newEnv(t)
	grantable(t, plugin.PermDockerControl)
	enableWithTargets(t, e, "web-1")
	perms := []plugin.Permission{plugin.PermDockerControl, plugin.PermNetOutbound, plugin.PermAlertsRaise}
	digest := e.addDockerPkg("2.0.0", perms, map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart", "kill"}}})
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Pending == nil {
		t.Fatalf("expected pending: %+v", rec)
	}
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Actor: "root", Via: "web", Accepted: perms, Pending: true, ConsentDigest: digest}); err != nil {
		t.Fatal(err)
	}
	rec, _ = e.store.Load("demo")
	if len(rec.GrantedScope.Perms[plugin.PermDockerControl].Targets) == 0 {
		t.Fatal("admin targets dropped by local consent")
	}
}
