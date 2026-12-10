package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func dockerControlStatus(trust plugin.Trust) plugin.Status {
	st := demoStatus()
	st.Trust = trust
	st.State = plugin.StateInstalled
	st.Running = false
	st.Granted = nil
	st.Manifest.Permissions = []manifest.Permission{manifest.PermMetricsPublish, manifest.PermDockerControl}
	st.Manifest.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}}}
	return st
}

func tierEnv(t *testing.T, trust plugin.Trust) (*pluginEnv, *fakeManager) {
	m := newFakeManager(dockerControlStatus(trust))
	e := newPluginEnv(t, m)
	e.d.API = fakeAPI{monitoring: core.MonitoringView{Containers: []core.MonitoringContainerView{{Name: "db"}, {Name: "web-1"}}}}
	e.h = newHandler(e.d)
	return e, m
}

func TestConsentGroupsByTier(t *testing.T) {
	e, _ := tierEnv(t, plugin.TrustVerified)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	hi, lo, verbs := strings.Index(body, ">High<"), strings.Index(body, ">Low<"), strings.Index(body, "restart")
	dc := strings.Index(body, "docker.control")
	if hi < 0 || lo < 0 || hi > lo || dc < hi || dc > lo || verbs < dc || verbs > lo {
		t.Errorf("tier grouping wrong (high %d low %d dc %d verbs %d):\n%s", hi, lo, dc, verbs, body)
	}
}

func TestConsentTargetPickerNothingPreselected(t *testing.T) {
	e, _ := tierEnv(t, plugin.TrustVerified)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	i := strings.Index(body, `name="targets.docker.control"`)
	if i < 0 {
		t.Fatalf("no picker:\n%s", body)
	}
	picker := body[i:]
	if j := strings.Index(picker, "</form>"); j > 0 {
		picker = picker[:j]
	}
	mustContain(t, picker, `value="all"`, `value="label"`, "trinetra.control=true", `value="db"`, `value="web-1"`, "reserved", "act on nothing")
	if strings.Contains(picker, "checked") {
		t.Errorf("picker preselects something:\n%s", picker)
	}
}

func TestEnablePostsTargets(t *testing.T) {
	e, m := tierEnv(t, plugin.TrustVerified)
	rr := e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"targets.docker.control": {"db", "web-*"}})
	if rr.Code != http.StatusSeeOther || len(m.enabled) != 1 {
		t.Fatalf("status %d enabled %d: %s", rr.Code, len(m.enabled), rr.Body.String())
	}
	got := m.enabled[0].Targets[manifest.PermDockerControl]
	if len(got) != 2 || got[0] != "db" || got[1] != "web-*" {
		t.Errorf("targets = %v", m.enabled[0].Targets)
	}
}

func TestEnableSplitsTypedTargets(t *testing.T) {
	e, m := tierEnv(t, plugin.TrustVerified)
	e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"targets.docker.control": {"db", " web-*, cache  db"}})
	if got := m.enabled[0].Targets[manifest.PermDockerControl]; len(got) != 3 || got[2] != "cache" {
		t.Errorf("targets = %v", got)
	}
}

func TestUnverifiedHighShowsTypedID(t *testing.T) {
	e, _ := tierEnv(t, plugin.TrustUnverified)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	mustContain(t, body, `name="typed_id"`, "Type the plugin id to confirm")
	e2, _ := tierEnv(t, plugin.TrustVerified)
	mustNotContain(t, e2.get(RoleAdmin, "/integrations/demo/enable").Body.String(), "typed_id")
}

func unverifiedAccept() map[string][]string {
	return map[string][]string{"accept": {"metrics.publish", "docker.control"}, "ack_risk": {"1"}}
}

func TestEnableWithoutTypedIDIs400(t *testing.T) {
	e, m := tierEnv(t, plugin.TrustUnverified)
	f := unverifiedAccept()
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", f); rr.Code != http.StatusBadRequest || len(m.enabled) != 0 {
		t.Fatalf("no typed id: %d enabled %d", rr.Code, len(m.enabled))
	}
	f["typed_id"] = []string{"other"}
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", f); rr.Code != http.StatusBadRequest || len(m.enabled) != 0 {
		t.Fatalf("wrong typed id: %d", rr.Code)
	}
	f["typed_id"] = []string{"demo"}
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", f); rr.Code != http.StatusSeeOther || m.enabled[0].TypedID != "demo" {
		t.Fatalf("typed id: %d %+v", rr.Code, m.enabled)
	}
}

func TestRiskCappedPageHasNoForm(t *testing.T) {
	e, _ := tierEnv(t, plugin.TrustUnverified)
	cfg := config.Default()
	cfg.Plugins.UnverifiedMaxRisk = "medium"
	e.d.Cfg = func() *config.Config { return cfg }
	e.h = newHandler(e.d)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	mustContain(t, body, "This plugin asks for docker.control (high). This host grants unverified plugins at most medium (plugins.unverified_max_risk).")
	mustNotContain(t, body, "Grant and enable", `action="/integrations/demo/enable"`)
}

func TestEnableMapsCapErrorsTo403(t *testing.T) {
	for _, err := range []error{protocol.ErrRiskCapped, protocol.ErrPushedControl} {
		e, m := tierEnv(t, plugin.TrustVerified)
		m.enableErr = err
		rr := e.post(RoleAdmin, "/integrations/demo/enable", nil)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), err.Error()) {
			t.Errorf("%v: %d %s", err, rr.Code, rr.Body.String())
		}
	}
}

func TestErrorsReadShownAsMedium(t *testing.T) {
	st := demoStatus()
	st.Trust = plugin.TrustVerified
	st.State = plugin.StateInstalled
	st.Running = false
	st.Granted = nil
	st.Manifest.Permissions = []manifest.Permission{manifest.PermErrorsRead}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	med, line := strings.Index(body, ">Medium<"), strings.Index(body, "error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis")
	if med < 0 || line < med || !strings.Contains(body, "errors.read") {
		t.Errorf("errors.read not under Medium (medium %d line %d):\n%s", med, line, body)
	}
}
