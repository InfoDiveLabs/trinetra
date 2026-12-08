package web

import (
	"net/http"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestWebUpdateWithNewPermissionsSendsAdminToConsent(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.updateRes = []plugin.UpdateResult{{ID: "demo", From: "1.0.0", To: "2.0.0", NeedsConsent: []plugin.Permission{plugin.PermFleetRead}}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/demo/update", nil)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/integrations/demo/enable?pending=1" {
		t.Fatalf("code %d location %q", rr.Code, rr.Header().Get("Location"))
	}
	if len(m.enabled) != 0 {
		t.Fatalf("update enabled the plugin without consent: %+v", m.enabled)
	}
}
