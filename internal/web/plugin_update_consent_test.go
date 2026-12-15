package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestWebUpdateWithNewPermissionsSendsAdminToConsent(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.updateRes = []plugin.UpdateResult{{ID: "demo", From: "1.0.0", To: "2.0.0", NeedsConsent: []manifest.Permission{manifest.PermFleetRead}}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/demo/update", nil)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/integrations/demo/enable?pending=1" {
		t.Fatalf("code %d location %q", rr.Code, rr.Header().Get("Location"))
	}
	if len(m.enabled) != 0 {
		t.Fatalf("update enabled the plugin without consent: %+v", m.enabled)
	}
}

func TestUpdateOfStoppedPluginFlashesEnableToStart(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.updateRes = []plugin.UpdateResult{{ID: "demo", From: "1.0.0", To: "2.0.0", NeedsEnable: true}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/demo/update", nil)
	loc := rr.Header().Get("Location")
	if rr.Code != http.StatusSeeOther || !strings.Contains(loc, "updated-enable") {
		t.Fatalf("code %d location %q", rr.Code, loc)
	}
	mustContain(t, e.get(RoleAdmin, loc).Body.String(), "Updated; the plugin is not enabled, so enable it to start it.")
}
