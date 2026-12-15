package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func capConsumer(reqs ...plugin.RequirementStatus) plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name = "digest", "digest", "Digest"
	st.Requires = reqs
	return st
}

func capProvider(id, name string, trust plugin.Trust, consumers ...string) plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name, st.Trust = id, id, name, trust
	st.Provides = []plugin.ProvideStatus{{Capability: "checks@1", Title: "Service checks", Minor: 2, Official: trust != plugin.TrustUnverified, Consumers: consumers}}
	return st
}

func mustContain(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q in:\n%s", w, body)
		}
	}
}

func mustNotContain(t *testing.T, body string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(body, w) {
			t.Errorf("unexpected %q in:\n%s", w, body)
		}
	}
}

func TestCapsUsesBound(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1", Title: "Service checks", Provider: "uptime", State: plugin.ReqBound})
	e := newPluginEnv(t, newFakeManager(c, capProvider("uptime", "Uptime", plugin.TrustVerified, "digest")))
	body := e.get(RoleAdmin, "/integrations/digest").Body.String()
	mustContain(t, body, "Uses", "Service checks", "uptime", "bound")
	mustNotContain(t, body, "/integrations/digest/bind", "unverified plugin")
}

func TestCapsUsesChooseOffersProviders(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1", Title: "Service checks", State: plugin.ReqChoose})
	e := newPluginEnv(t, newFakeManager(c, capProvider("uptime", "Uptime", plugin.TrustVerified), capProvider("pingy", "Pingy", plugin.TrustUnverified)))
	body := e.get(RoleAdmin, "/integrations/digest").Body.String()
	mustContain(t, body, `action="/integrations/digest/bind"`, `name="capability" value="checks@1"`, `<option value="uptime"`, `<option value="pingy"`, "choose")
}

func TestCapsUsesTooOldOffersOnlyNewEnoughProviders(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1.3", Title: "Service checks", Provider: "uptime", State: plugin.ReqTooOld})
	newer := capProvider("fresh", "Fresh", plugin.TrustVerified)
	newer.Provides[0].Minor = 3
	e := newPluginEnv(t, newFakeManager(c, capProvider("uptime", "Uptime", plugin.TrustVerified), newer))
	body := e.get(RoleAdmin, "/integrations/digest").Body.String()
	mustContain(t, body, "too-old", `<option value="fresh"`)
	mustNotContain(t, body, `<option value="uptime"`)
}

func TestCapsUnverifiedProviderNoticeOnBothPages(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1", Title: "Service checks", Provider: "pingy", Unverified: true, State: plugin.ReqBound})
	p := capProvider("pingy", "Pingy", plugin.TrustUnverified, "digest")
	p.Provides[0].Compared = true
	e := newPluginEnv(t, newFakeManager(c, p))
	const want = "uses an unverified plugin for Service checks"
	mustContain(t, e.get(RoleAdmin, "/integrations/digest").Body.String(), want)
	pb := e.get(RoleAdmin, "/integrations/pingy").Body.String()
	mustContain(t, pb, want, "Provides", "Service checks", "digest", "contract differs from the registry")
}

func TestCapsOfficialProviderHasNoDiffNote(t *testing.T) {
	e := newPluginEnv(t, newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest")))
	body := e.get(RoleAdmin, "/integrations/uptime").Body.String()
	mustContain(t, body, "Provides", "Service checks", "Used by other plugins")
	mustNotContain(t, body, "checks@1", "minor 2")
	mustNotContain(t, body, "contract differs from the registry", "unverified plugin")
}

func TestCapsUsesEscapesTitles(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1", Title: "<script>x</script>", State: plugin.ReqUnbound})
	e := newPluginEnv(t, newFakeManager(c))
	body := e.get(RoleAdmin, "/integrations/digest").Body.String()
	mustNotContain(t, body, "<script>x</script>")
}

func TestCapsBindNeedsAdminAndCSRF(t *testing.T) {
	m := newFakeManager(capConsumer(), capProvider("uptime", "Uptime", plugin.TrustVerified))
	e := newPluginEnv(t, m)
	form := map[string][]string{"capability": {"checks@1"}, "provider": {"uptime"}}
	if rr := e.post(RoleViewer, "/integrations/digest/bind", form); rr.Code != http.StatusForbidden {
		t.Errorf("viewer = %d", rr.Code)
	}
	if rr := e.post(RoleResponder, "/integrations/digest/bind", form); rr.Code != http.StatusForbidden {
		t.Errorf("responder = %d", rr.Code)
	}
	req := seedSignedInRequest(t, e.users, e.sessions, RoleAdmin, http.MethodGet, "/")
	if rr := e.postRaw(req.Cookies()[0], "/integrations/digest/bind", form); rr.Code != http.StatusForbidden {
		t.Errorf("no csrf = %d", rr.Code)
	}
	if len(m.binds) != 0 {
		t.Fatalf("Bind ran without admin and csrf: %+v", m.binds)
	}
	rr := e.post(RoleAdmin, "/integrations/digest/bind", form)
	if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), "/integrations/digest") {
		t.Fatalf("bind = %d %s", rr.Code, rr.Header().Get("Location"))
	}
	if len(m.binds) != 1 {
		t.Fatalf("binds: %+v", m.binds)
	}
	b := m.binds[0]
	if b.Consumer != "digest" || b.Capability != "checks@1" || b.Provider != "uptime" || b.Via != "web" || b.Actor == "" {
		t.Errorf("bind request: %+v", b)
	}
	if !strings.Contains(readAuditActions(t, e.d.StateDir), "plugin.bind") {
		t.Error("bind not audited")
	}
}

func TestCapsBindRejectsBadInputAndShowsError(t *testing.T) {
	m := newFakeManager(capConsumer())
	e := newPluginEnv(t, m)
	for _, f := range []map[string][]string{
		{"capability": {"bad"}, "provider": {"uptime"}},
		{"capability": {"checks@1"}, "provider": {"../x"}},
		{"capability": {"checks@1"}},
	} {
		if rr := e.post(RoleAdmin, "/integrations/digest/bind", f); rr.Code != http.StatusBadRequest {
			t.Errorf("%v = %d", f, rr.Code)
		}
	}
	if len(m.binds) != 0 {
		t.Fatal("Bind ran for invalid input")
	}
	m.bindErr = protocol.ErrProvider
	rr := e.post(RoleAdmin, "/integrations/digest/bind", map[string][]string{"capability": {"checks@1"}, "provider": {"uptime"}})
	if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), "flash=bind-error") {
		t.Errorf("bind error = %d %s", rr.Code, rr.Header().Get("Location"))
	}
}

func demoPlan() plugin.InstallPlan {
	return plugin.InstallPlan{
		Steps: []plugin.PlanStep{
			{ID: "uptime", Name: "Uptime", Version: "1.0.0", Trust: plugin.TrustVerified, Permissions: []manifest.Permission{manifest.PermMetricsPublish}, Provides: []string{"checks@1"}, For: "digest", SHA256: "aa11", Details: []string{"metrics.publish: only uptime_*"}},
			{ID: "digest", Name: "Digest", Version: "2.0.0", Trust: plugin.TrustVerified, SHA256: "bb22"},
		},
		Notes:   []string{"choose a provider: trinetra plugin bind digest checks@1 pingy"},
		Choices: []plugin.PlanChoice{{Consumer: "digest", Capability: "checks@1", Provider: "pingy", Default: "uptime"}},
	}
}

func TestCapsInstallRendersPlanForMultiStep(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"digest@2.0.0"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("code %d", rr.Code)
	}
	if len(m.installed) != 0 {
		t.Fatalf("installed before confirmation: %+v", m.installed)
	}
	body := rr.Body.String()
	mustNotContain(t, body, "trinetra plugin")
	mustContain(t, body, `action="/integrations/install-plan"`, "also installs: Uptime (provides checks@1)", "metrics.publish", "only uptime_*", "Choose a provider for checks@1", "pingy", `name="ref" value="digest@2.0.0"`,
		`name="plan_digest" value="`+plugin.DepsDigest(m.plan.Steps)+`"`, "Digest", "2.0.0")
}

func TestCapsInstallSingleStepInstallsDirectly(t *testing.T) {
	m := newFakeManager()
	m.plan = plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "demo", Version: "1.0.0", SHA256: "cc"}}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"demo@1.0.0"}})
	if rr.Code != http.StatusSeeOther || len(m.installed) != 1 {
		t.Fatalf("code %d installed %+v", rr.Code, m.installed)
	}
}

func TestCapsInstallPlanNoVerifiedProviderMessage(t *testing.T) {
	m := newFakeManager()
	m.planErr = errString("checks@1 has no verified provider; install one first")
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"digest"}})
	if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), "flash=install-no-provider") {
		t.Fatalf("%d %s", rr.Code, rr.Header().Get("Location"))
	}
	if len(m.installed) != 0 {
		t.Fatal("installed")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func planForm(m *fakeManager) map[string][]string {
	return map[string][]string{"ref": {"digest@2.0.0"}, "plan_digest": {plugin.DepsDigest(m.plan.Steps)}, "confirm_plan": {"1"}}
}

func TestCapsInstallPlanInstallsInOrderAndEnables(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	up := demoStatus()
	up.ID, up.Manifest.ID, up.PackageSHA256 = "uptime", "uptime", "aa11"
	dg := demoStatus()
	dg.ID, dg.Manifest.ID, dg.PackageSHA256 = "digest", "digest", "bb22"
	up.State, dg.State = plugin.StateInstalled, plugin.StateInstalled
	m.statuses["uptime"], m.statuses["digest"] = up, dg
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install-plan", planForm(m))
	if rr.Code != http.StatusSeeOther || !strings.HasPrefix(rr.Header().Get("Location"), "/integrations/digest") {
		t.Fatalf("%d %s", rr.Code, rr.Header().Get("Location"))
	}
	want := []string{"install uptime@1.0.0", "enable uptime", "install digest@2.0.0", "enable digest"}
	if strings.Join(m.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v want %v", m.calls, want)
	}
	if !m.installed[0].RequireVerified || m.installed[0].ExpectSHA256 != "aa11" || m.installed[1].ExpectSHA256 != "bb22" || m.installed[0].Via != "web" {
		t.Errorf("install pins: %+v", m.installed)
	}
	if m.enabled[0].AcknowledgedRisk || len(m.enabled[0].Accepted) != 1 || m.enabled[0].Via != "web" {
		t.Errorf("enable: %+v", m.enabled[0])
	}
	a := readAuditActions(t, e.d.StateDir)
	mustContain(t, a, "plugin.install", "plugin.enable")
}

func TestCapsInstallPlanGuards(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	e := newPluginEnv(t, m)
	if rr := e.post(RoleViewer, "/integrations/install-plan", planForm(m)); rr.Code != http.StatusForbidden {
		t.Errorf("viewer %d", rr.Code)
	}
	req := seedSignedInRequest(t, e.users, e.sessions, RoleAdmin, http.MethodGet, "/")
	if rr := e.postRaw(req.Cookies()[0], "/integrations/install-plan", planForm(m)); rr.Code != http.StatusForbidden {
		t.Errorf("no csrf %d", rr.Code)
	}
	noConfirm := planForm(m)
	delete(noConfirm, "confirm_plan")
	if rr := e.post(RoleAdmin, "/integrations/install-plan", noConfirm); rr.Code != http.StatusBadRequest {
		t.Errorf("no confirm %d", rr.Code)
	}
	stale := planForm(m)
	stale["plan_digest"] = []string{"deadbeef"}
	if rr := e.post(RoleAdmin, "/integrations/install-plan", stale); rr.Code != http.StatusConflict {
		t.Errorf("stale %d", rr.Code)
	}
	if len(m.installed) != 0 {
		t.Fatalf("installs ran: %+v", m.installed)
	}
}

func TestCapsInstallPlanNeverInstallsUnverifiedProvider(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	m.plan.Steps[0].Trust = plugin.TrustUnverified
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install-plan", planForm(m))
	if rr.Code != http.StatusBadRequest || len(m.installed) != 0 {
		t.Fatalf("%d %+v", rr.Code, m.installed)
	}
}

func TestCapsInstallPlanUnverifiedRootGoesToConsent(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	m.plan.Steps[1].Trust = plugin.TrustUnverified
	up := demoStatus()
	up.ID, up.Manifest.ID, up.PackageSHA256 = "uptime", "uptime", "aa11"
	m.statuses["uptime"] = up
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install-plan", planForm(m))
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/integrations/digest/enable" {
		t.Fatalf("%d %s", rr.Code, rr.Header().Get("Location"))
	}
	for _, en := range m.enabled {
		if en.ID == "digest" {
			t.Fatal("unverified root enabled without its own consent")
		}
	}
}

func TestCapsPlanPageHidesNothingForUnverifiedRoot(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	m.plan.Steps[1].Trust = plugin.TrustUnverified
	e := newPluginEnv(t, m)
	body := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"digest@2.0.0"}}).Body.String()
	mustContain(t, body, "Unverified", "asks for its own consent")
}

func TestCapsConsentNotesAndPendingChanges(t *testing.T) {
	st := capConsumer()
	st.ConsentNotes = []string{"Uses Service checks from Uptime: can call: list"}
	st.Pending = &plugin.PendingUpdate{
		Version:         "3.0.0",
		Manifest:        manifest.Manifest{ID: "digest", Name: "Digest", Version: "3.0.0"},
		Trust:           plugin.TrustVerified,
		NewRequires:     []string{"notify@1"},
		NewProvides:     []string{"report@1"},
		RemovedProvides: []string{"checks@1"},
		Affected:        []string{"digest2", "other"},
	}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/digest/enable?pending=1").Body.String()
	mustContain(t, body, "notify@1", "report@1", "checks@1", "digest2", "other", "Uses Service checks from Uptime")
	plain := e.get(RoleAdmin, "/integrations/digest/enable").Body.String()
	mustContain(t, plain, "Uses Service checks from Uptime")
	mustNotContain(t, plain, "notify@1")
}

func TestCapsDisableListsConsumers(t *testing.T) {
	e := newPluginEnv(t, newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest", "report")))
	body := e.get(RoleAdmin, "/integrations/uptime").Body.String()
	mustContain(t, body, "Disabling Uptime affects", "digest", "report")
}

func TestCapsRemoveGuardComesFromManager(t *testing.T) {
	m := newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest"))
	m.removeErr = fmt.Errorf("%w: uptime provides checks@1 to: digest; uninstall them first or use --force", protocol.ErrRemoveGuard)
	m.forceResult = []string{"digest"}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/uptime/remove", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("guard code %d", rr.Code)
	}
	mustContain(t, rr.Body.String(), "uptime provides checks@1 to: digest", `name="force" value="1"`)
	if len(m.forced) != 0 {
		t.Fatal("forced early")
	}
	rr = e.post(RoleAdmin, "/integrations/uptime/remove", map[string][]string{"force": {"1"}})
	if rr.Code != http.StatusSeeOther || len(m.forced) != 1 {
		t.Fatalf("force: %d %v", rr.Code, m.forced)
	}
	mustContain(t, readAuditActions(t, e.d.StateDir), "plugin.remove")
}

func TestCapsRemoveUnguardedEvenWithListedConsumers(t *testing.T) {
	m := newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest"))
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/uptime/remove", nil)
	if rr.Code != http.StatusSeeOther || len(m.removed) != 1 || len(m.forced) != 0 {
		t.Fatalf("%d %v %v", rr.Code, m.removed, m.forced)
	}
}

func TestCapsRemoveOtherErrorIsNotAGuard(t *testing.T) {
	m := newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified))
	m.removeErr = errString("disk on fire")
	e := newPluginEnv(t, m)
	if rr := e.post(RoleAdmin, "/integrations/uptime/remove", nil); rr.Code != http.StatusInternalServerError {
		t.Fatalf("%d", rr.Code)
	}
}

func TestCapsInstallRendersPlanForNotesAlone(t *testing.T) {
	m := newFakeManager()
	m.plan = plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "digest", Name: "Digest", Version: "2.0.0", Trust: plugin.TrustVerified, SHA256: "bb22"}},
		Choices: []plugin.PlanChoice{{Consumer: "digest", Capability: "checks@1", Provider: "pingy"}}}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"digest@2.0.0"}})
	if rr.Code != http.StatusOK || len(m.installed) != 0 {
		t.Fatalf("%d %+v", rr.Code, m.installed)
	}
	mustContain(t, rr.Body.String(), "Choose a provider for checks@1", "/integrations/install-plan")
	mustNotContain(t, rr.Body.String(), "also installs what it needs", "trinetra plugin")
}

func TestCapsInstallPlanUpdatesInstalledProviderAndHandsOffPending(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	m.plan.Steps[0].Installed = true
	m.pending = map[string]bool{"uptime": true}
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install-plan", planForm(m))
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/integrations/uptime/enable?paused=digest&pending=1" {
		t.Fatalf("%d %s", rr.Code, rr.Header().Get("Location"))
	}
	if len(m.installed) != 1 || m.installed[0].Ref != "uptime@1.0.0" || m.installed[0].ExpectSHA256 != "aa11" || !m.installed[0].RequireVerified {
		t.Fatalf("installs: %+v", m.installed)
	}
	if len(m.enabled) != 0 {
		t.Fatal("enabled before consent")
	}
}

func TestCapsInstallPlanRefusesChangedPackage(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	up := demoStatus()
	up.ID, up.Manifest.ID, up.PackageSHA256 = "uptime", "uptime", "other"
	m.statuses["uptime"] = up
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/install-plan", planForm(m))
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "changed since you reviewed it; review again") {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	if len(m.enabled) != 0 {
		t.Fatal("enabled a changed package")
	}
}

func TestCapsBindOptionsOnlyEnabledProviders(t *testing.T) {
	c := capConsumer(plugin.RequirementStatus{Capability: "checks@1", Title: "Service checks", State: plugin.ReqChoose})
	off := capProvider("sleepy", "Sleepy", plugin.TrustVerified)
	off.State = plugin.StateInstalled
	e := newPluginEnv(t, newFakeManager(c, capProvider("uptime", "Uptime", plugin.TrustVerified), off))
	body := e.get(RoleAdmin, "/integrations/digest").Body.String()
	mustContain(t, body, `<option value="uptime"`)
	mustNotContain(t, body, `<option value="sleepy"`)
}

func TestCapsPendingUpdateListsRebinds(t *testing.T) {
	st := capProvider("comm", "Comm", plugin.TrustUnverified)
	st.Pending = &plugin.PendingUpdate{Version: "1.1.0", Manifest: manifest.Manifest{ID: "comm", Name: "Comm", Version: "1.1.0"},
		Trust: plugin.TrustUnverified, Rebind: []string{"slo"}}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/comm/enable?pending=1").Body.String()
	mustContain(t, body, "Needs a new bind after this update", "slo")
}

func TestCapsRemoveGuardSpeaksWeb(t *testing.T) {
	m := newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest", "old", "report"))
	m.removeErr = fmt.Errorf("%w: uptime provides checks@1 to: digest; inv@1 to: report; uninstall them first or use --force", protocol.ErrRemoveGuard)
	e := newPluginEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/uptime/remove", nil)
	body := rr.Body.String()
	mustContain(t, body, "uptime provides checks@1 to: digest; inv@1 to: report", "Remove and disable digest, report")
	mustNotContain(t, body, "--force", "disable digest, old")
}

func TestCapsPausedPlanExplainsOnConsentPage(t *testing.T) {
	st := capProvider("uptime", "Uptime", plugin.TrustVerified)
	st.Pending = &plugin.PendingUpdate{Version: "1.1.0", Manifest: manifest.Manifest{ID: "uptime", Name: "Uptime", Version: "1.1.0"}, Trust: plugin.TrustVerified}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/uptime/enable?pending=1&paused=digest").Body.String()
	mustContain(t, body, "Installing digest stopped here", "install digest again")
	mustNotContain(t, e.get(RoleAdmin, "/integrations/uptime/enable?pending=1").Body.String(), "stopped here")
}

func TestCapsPlanWordsAnUpdatedProvider(t *testing.T) {
	m := newFakeManager()
	m.plan = demoPlan()
	m.plan.Steps[0].Installed = true
	e := newPluginEnv(t, m)
	body := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"digest@2.0.0"}}).Body.String()
	mustContain(t, body, "already installed: updated in place, and stays enabled or disabled as it is")
	mustNotContain(t, body, "Each step is installed and enabled")
}

func TestCapsProvidesWithoutCatalogSaysNotCompared(t *testing.T) {
	st := capProvider("comm", "Comm", plugin.TrustUnverified)
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/comm").Body.String()
	mustContain(t, body, "not compared with the registry: its capability catalog is not available")
	mustNotContain(t, body, "contract differs from the registry")
	st.Provides[0].Compared = true
	e = newPluginEnv(t, newFakeManager(st))
	mustContain(t, e.get(RoleAdmin, "/integrations/comm").Body.String(), "contract differs from the registry")
}
