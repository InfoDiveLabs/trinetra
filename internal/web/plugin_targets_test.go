package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type targetsManager struct {
	*fakeManager
	mu   sync.Mutex
	sets []plugin.SetTargetsRequest
	err  error
}

func (m *targetsManager) SetTargets(r plugin.SetTargetsRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets = append(m.sets, r)
	return m.err
}

func enabledDockerStatus() plugin.Status {
	st := dockerControlStatus(plugin.TrustVerified)
	st.State = plugin.StateEnabled
	st.Granted = st.Manifest.Permissions
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web-*"}}}}
	return st
}

func targetsEnv(t *testing.T) (*pluginEnv, *targetsManager) {
	tm := &targetsManager{fakeManager: newFakeManager(enabledDockerStatus())}
	e := newPluginEnv(t, nil)
	e.d.Plugins = func() plugin.Manager { return tm }
	e.h = newHandler(e.d)
	return e, tm
}

func TestTargetsFormAdminOnly(t *testing.T) {
	e, tm := targetsEnv(t)
	form := map[string][]string{"targets.docker.control": {"db", "web-*"}}
	if rr := e.post(RoleResponder, "/integrations/demo/targets", form); rr.Code != http.StatusForbidden || len(tm.sets) != 0 {
		t.Fatalf("responder: %d sets %d", rr.Code, len(tm.sets))
	}
	rr := e.post(RoleAdmin, "/integrations/demo/targets", form)
	if rr.Code != http.StatusSeeOther || len(tm.sets) != 1 {
		t.Fatalf("admin: %d sets %d: %s", rr.Code, len(tm.sets), rr.Body.String())
	}
	got := tm.sets[0]
	if got.ID != "demo" || got.Via != "web" || got.Actor == "" || len(got.Targets[manifest.PermDockerControl]) != 2 {
		t.Errorf("set targets: %+v", got)
	}
	if a := readAuditActions(t, e.d.StateDir); !strings.Contains(a, "plugin.scope") || !strings.Contains(a, "docker.control") {
		t.Errorf("audit: %s", a)
	}
}

func TestTargetsFormClearsWithEmptyChoice(t *testing.T) {
	e, tm := targetsEnv(t)
	if rr := e.post(RoleAdmin, "/integrations/demo/targets", nil); rr.Code != http.StatusSeeOther {
		t.Fatalf("status %d", rr.Code)
	}
	if got, ok := tm.sets[0].Targets[manifest.PermDockerControl]; !ok || len(got) != 0 {
		t.Errorf("targets = %v", tm.sets[0].Targets)
	}
}

func TestPluginPageShowsCurrentTargets(t *testing.T) {
	e, _ := targetsEnv(t)
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	mustContain(t, body, `action="/integrations/demo/targets"`, `name="targets.docker.control"`, "web-*")
}

func TestPushDialogHasGateSentence(t *testing.T) {
	m := newFakeManager(dockerControlStatus(plugin.TrustVerified))
	e := masterPluginEnv(t, m)
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	mustContain(t, body, "A node accepts a plugin that can change the host only when its own plugins.accept_pushed_control is true. A node that refuses shows failed with the reason.",
		"arrives with no targets on the child", `name="targets.docker.control"`)
}

func TestPushPostsTargetsAndTypedID(t *testing.T) {
	m := newFakeManager(dockerControlStatus(plugin.TrustUnverified))
	e := masterPluginEnv(t, m)
	shown := shownPermsFor(m.statuses["demo"].Manifest)
	f := map[string][]string{"node": {"n1"}, "shown_perms": {shown}, "accept": {"metrics.publish", "docker.control"}, "ack_risk": {"1"},
		"targets.docker.control": {"db"}}
	if rr := e.post(RoleAdmin, "/integrations/demo/push", f); rr.Code != http.StatusBadRequest || len(m.pushed) != 0 {
		t.Fatalf("no typed id: %d", rr.Code)
	}
	f["typed_id"] = []string{"demo"}
	if rr := e.post(RoleAdmin, "/integrations/demo/push", f); rr.Code != http.StatusSeeOther || len(m.pushed) != 1 {
		t.Fatalf("push: %d", rr.Code)
	}
	if p := m.pushed[0]; p.TypedID != "demo" || len(p.Targets[manifest.PermDockerControl]) != 1 {
		t.Errorf("push request: %+v", p)
	}
}

func TestTargetsRoundTripFromAllToNames(t *testing.T) {
	e, tm := targetsEnv(t)
	st := tm.statuses["demo"]
	st.GrantedScope.Perms[manifest.PermDockerControl] = manifest.PermScope{Verbs: []string{"restart"}, Targets: []string{"all"}}
	tm.statuses["demo"] = st
	page := e.get(RoleAdmin, "/integrations/demo").Body.String()
	mustContain(t, page, `value=""`, "Only the names below")
	if !strings.Contains(page, `value="all" checked`) {
		t.Errorf("all not preselected:\n%s", page)
	}
	if rr := e.post(RoleAdmin, "/integrations/demo/targets", map[string][]string{"targets.docker.control": {"", "db"}}); rr.Code != http.StatusSeeOther {
		t.Fatalf("status %d", rr.Code)
	}
	if got := tm.sets[0].Targets[manifest.PermDockerControl]; len(got) != 1 || got[0] != "db" {
		t.Errorf("targets = %v", got)
	}
}

func TestTargetsRestartFailureSaysSaved(t *testing.T) {
	e, tm := targetsEnv(t)
	tm.err = &plugin.ScopeRestartError{ID: "demo", Err: errors.New("sandbox missing")}
	rr := e.post(RoleAdmin, "/integrations/demo/targets", map[string][]string{"targets.docker.control": {"db"}})
	body := rr.Body.String()
	if !strings.Contains(body, "The targets were saved, but the plugin could not be restarted with them and is now marked failed: sandbox missing. Re-enable it to retry.") ||
		strings.Contains(body, "were not saved") {
		t.Fatalf("%d: %s", rr.Code, body)
	}
	if a := readAuditActions(t, e.d.StateDir); !strings.Contains(a, "plugin.scope") {
		t.Errorf("no scope audit line: %s", a)
	}
}

func TestTargetsUnchangedWritesNoAudit(t *testing.T) {
	e, tm := targetsEnv(t)
	if rr := e.post(RoleAdmin, "/integrations/demo/targets", map[string][]string{"targets.docker.control": {"web-*"}}); rr.Code != http.StatusSeeOther || len(tm.sets) != 1 {
		t.Fatalf("%d sets %d", rr.Code, len(tm.sets))
	}
	if a := readAuditActions(t, e.d.StateDir); strings.Contains(a, "plugin.scope") {
		t.Errorf("unchanged targets audited: %s", a)
	}
}

func TestTargetsFormSaysSavingRestarts(t *testing.T) {
	e, _ := targetsEnv(t)
	if body := e.get(RoleAdmin, "/integrations/demo").Body.String(); !strings.Contains(body, "Saving restarts the plugin") {
		t.Errorf("no restart note on the targets form")
	}
}

func failedDockerEnv(t *testing.T) (*pluginEnv, *fakeManager) {
	st := enabledDockerStatus()
	st.State = plugin.StateFailed
	m := newFakeManager(st)
	return newPluginEnv(t, m), m
}

func TestConsentForFailedPluginPrefillsTargets(t *testing.T) {
	e, _ := failedDockerEnv(t)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	mustContain(t, body, `name="targets.docker.control" value="web-*"`)
}

func TestReenableFailedWithNoPicksClearsTargets(t *testing.T) {
	e, m := failedDockerEnv(t)
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", nil); rr.Code != http.StatusSeeOther || len(m.enabled) != 1 {
		t.Fatalf("status %d enables %d: %s", rr.Code, len(m.enabled), rr.Body.String())
	}
	if got, ok := m.enabled[0].Targets[manifest.PermDockerControl]; !ok || len(got) != 0 {
		t.Errorf("targets = %v", m.enabled[0].Targets)
	}
}

func TestEnableInstalledWithNoPicksSendsNoTargets(t *testing.T) {
	st := dockerControlStatus(plugin.TrustVerified)
	st.State = plugin.StateInstalled
	m := newFakeManager(st)
	e := newPluginEnv(t, m)
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", nil); rr.Code != http.StatusSeeOther || len(m.enabled) != 1 {
		t.Fatalf("status %d enables %d: %s", rr.Code, len(m.enabled), rr.Body.String())
	}
	if m.enabled[0].Targets != nil {
		t.Errorf("targets = %v", m.enabled[0].Targets)
	}
}

func TestAcceptPendingUpdateKeepsUnshownTargets(t *testing.T) {
	st := enabledDockerStatus()
	perms := append(slices.Clone(st.Manifest.Permissions), manifest.PermHostInfo)
	st.Pending = &plugin.PendingUpdate{
		Version:        "2.0.0",
		Manifest:       manifest.Manifest{ID: "demo", Version: "2.0.0", Permissions: perms, PermScopes: st.Manifest.PermScopes},
		NewPermissions: []manifest.Permission{manifest.PermHostInfo},
		Trust:          plugin.TrustVerified,
	}
	m := newFakeManager(st)
	e := newPluginEnv(t, m)
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"pending": {"1"}, "version": {"2.0.0"}}); rr.Code != http.StatusSeeOther || len(m.enabled) != 1 {
		t.Fatalf("status %d enables %d: %s", rr.Code, len(m.enabled), rr.Body.String())
	}
	if got, ok := m.enabled[0].Targets[manifest.PermDockerControl]; ok {
		t.Errorf("unshown docker.control targets sent as %v; the stored web-* would be cleared", got)
	}
}

func TestPickerSelectorClearsTickedNames(t *testing.T) {
	e, _ := targetsEnv(t)
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	mustContain(t, body, `<div class="target-picker" data-target-picker>`, `type="radio" name="targets.docker.control" value="all"`)
	b, err := assetsFS.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(b), "closest('[data-target-picker]')", "b.checked=false")
}
