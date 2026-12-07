package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestContainerMonitoringToggleAdmin(t *testing.T) {
	d, cfg, called := configTestDeps(t)

	rr := postFormAsRole(t, d, RoleAdmin, "/api/container/monitoring", url.Values{"name": {"web"}, "enabled": {"false"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("pause status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if !*called {
		t.Fatal("ApplyConfig not called")
	}
	if (*cfg).TargetEnabled("docker:web") {
		t.Error("docker:web still enabled after pause")
	}
	if !strings.Contains(rr.Body.String(), `"enabled":false`) {
		t.Errorf("body = %s", rr.Body.String())
	}

	rr = postFormAsRole(t, d, RoleAdmin, "/api/container/monitoring", url.Values{"name": {"web"}, "enabled": {"true"}})
	if rr.Code != http.StatusOK || !(*cfg).TargetEnabled("docker:web") {
		t.Fatalf("resume status = %d enabled=%v", rr.Code, (*cfg).TargetEnabled("docker:web"))
	}
}

func TestContainerMonitoringToggleDenied(t *testing.T) {
	d, cfg, called := configTestDeps(t)
	for _, role := range []Role{RoleViewer, RoleResponder} {
		rr := postFormAsRole(t, d, role, "/api/container/monitoring", url.Values{"name": {"web"}, "enabled": {"false"}})
		if rr.Code == http.StatusOK {
			t.Errorf("%s got 200", role)
		}
	}
	if *called || !(*cfg).TargetEnabled("docker:web") {
		t.Error("config changed by a non-admin")
	}
}

func TestContainerMonitoringToggleValidation(t *testing.T) {
	d, _, called := configTestDeps(t)
	for _, f := range []url.Values{
		{"enabled": {"false"}},
		{"name": {"web"}},
		{"name": {"web"}, "enabled": {"maybe"}},
	} {
		rr := postFormAsRole(t, d, RoleAdmin, "/api/container/monitoring", f)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("form %v status = %d, want 400", f, rr.Code)
		}
	}
	if *called {
		t.Error("ApplyConfig called on invalid input")
	}
}

func TestContainerMonitoringToggleRejectsRemoteNode(t *testing.T) {
	d, _, called := configTestDeps(t)
	rr := postFormAsRole(t, d, RoleAdmin, "/n/child1/api/container/monitoring", url.Values{"name": {"web"}, "enabled": {"false"}})
	if rr.Code == http.StatusOK || *called {
		t.Fatalf("remote node toggle status = %d called=%v", rr.Code, *called)
	}
}
