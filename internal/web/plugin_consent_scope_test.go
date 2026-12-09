package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func scopedStatus(trust plugin.Trust) plugin.Status {
	st := demoStatus()
	st.Trust = trust
	st.State = plugin.StateInstalled
	st.Running = false
	st.Granted = nil
	st.Manifest.HostAPI = "^1.2"
	st.Manifest.Permissions = []manifest.Permission{manifest.PermLogsFiles, manifest.PermResourcesRaise}
	st.Manifest.LogFiles = []string{"/var/log/nginx/*.log"}
	st.Manifest.Resources = &manifest.Resources{Memory: "1G"}
	return st
}

func TestConsentPageListsScopeDetails(t *testing.T) {
	e := newPluginEnv(t, newFakeManager(scopedStatus(plugin.TrustVerified)))
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	for _, want := range []string{"/var/log/nginx/*.log", "memory 1G (default 256M)"} {
		if !strings.Contains(body, want) {
			t.Errorf("consent page lacks %q:\n%s", want, body)
		}
	}
	e = newPluginEnv(t, newFakeManager(scopedStatus(plugin.TrustUnverified)))
	body = e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	if strings.Count(body, `name="accept"`) != 2 || !strings.Contains(body, `value="logs.files"`) || !strings.Contains(body, `value="resources.raise"`) ||
		!strings.Contains(body, "/var/log/nginx/*.log") || !strings.Contains(body, "memory 1G (default 256M)") {
		t.Errorf("unverified consent page wrong:\n%s", body)
	}
}

func TestPendingConsentShowsWidenedScope(t *testing.T) {
	st := scopedStatus(plugin.TrustVerified)
	st.State = plugin.StateEnabled
	st.Granted = st.Manifest.Permissions
	next := st.Manifest
	next.Version = "1.2.1"
	next.LogFiles = []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}
	st.Pending = &plugin.PendingUpdate{Version: "1.2.1", Manifest: next, Trust: plugin.TrustVerified,
		NewPermissions: []manifest.Permission{manifest.PermLogsFiles}}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo/enable?pending=1").Body.String()
	if !strings.Contains(body, "logs.files") || !strings.Contains(body, "/var/log/mysql/*.log") || strings.Contains(body, "No special permissions are requested") {
		t.Errorf("pending page wrong:\n%s", body)
	}
}

func TestPendingConsentMarksNewScope(t *testing.T) {
	st := scopedStatus(plugin.TrustVerified)
	st.State = plugin.StateEnabled
	st.Granted = st.Manifest.Permissions
	next := st.Manifest
	next.Version = "1.2.1"
	next.LogFiles = []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}
	st.Pending = &plugin.PendingUpdate{Version: "1.2.1", Manifest: next, Trust: plugin.TrustVerified,
		NewPermissions: []manifest.Permission{manifest.PermLogsFiles}}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo/enable?pending=1").Body.String()
	mustContain(t, body, `<span class="badge ok">new</span> /var/log/mysql/*.log`, `<span class="note">already granted</span> /var/log/nginx/*.log`)
	mustNotContain(t, body, `new</span> /var/log/nginx`)
}

func TestIntegrationsListShowsPendingBadge(t *testing.T) {
	st := scopedStatus(plugin.TrustVerified)
	st.State = plugin.StateEnabled
	st.Pending = &plugin.PendingUpdate{Version: "1.2.1", Manifest: st.Manifest, Trust: plugin.TrustVerified}
	e := newPluginEnv(t, newFakeManager(st))
	mustContain(t, e.get(RoleAdmin, "/integrations").Body.String(), "Update 1.2.1 awaits review")
	e = newPluginEnv(t, newFakeManager(scopedStatus(plugin.TrustVerified)))
	mustNotContain(t, e.get(RoleAdmin, "/integrations").Body.String(), "awaits review")
}

func TestUnverifiedConsentWarningIsOneParagraph(t *testing.T) {
	e := newPluginEnv(t, newFakeManager(scopedStatus(plugin.TrustUnverified)))
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	i := strings.Index(body, "WARNING:")
	if i < 0 {
		t.Fatal(body)
	}
	para := body[i : i+strings.Index(body[i:], "</p>")]
	if strings.Contains(para, "\n") {
		t.Fatalf("hard-wrapped: %q", para)
	}
	mustContain(t, para, "will run on this host with the permissions")
}

func TestPushRejectsStaleScope(t *testing.T) {
	st := scopedStatus(plugin.TrustVerified)
	m := newFakeManager(st)
	e := masterPluginEnv(t, m)
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	if !strings.Contains(body, "/var/log/nginx/*.log") || !strings.Contains(body, "Each node applies its own limits and log roots; a node that refuses shows failed with the reason.") {
		t.Errorf("push form lacks scope or the per-node sentence:\n%s", body)
	}
	shown := shownPermsFor(st.Manifest)
	st.Manifest.LogFiles = []string{"/var/log/*.log"}
	m.statuses["demo"] = st
	rr := e.post(RoleAdmin, "/integrations/demo/push", map[string][]string{"node": {"web1"}, "shown_perms": {shown}})
	if rr.Code != http.StatusConflict || len(m.pushed) != 0 {
		t.Fatalf("push with a stale scope = %d, pushed %d", rr.Code, len(m.pushed))
	}
	st.Manifest.LogFiles = []string{"/var/log/nginx/*.log"}
	m.statuses["demo"] = st
	if rr := e.post(RoleAdmin, "/integrations/demo/push", map[string][]string{"node": {"web1"}, "shown_perms": {shown}}); rr.Code != http.StatusSeeOther {
		t.Fatalf("push with a current token = %d", rr.Code)
	}
}

func TestConsentFormCarriesDigestToEnable(t *testing.T) {
	st := scopedStatus(plugin.TrustVerified)
	m := newFakeManager(st)
	e := newPluginEnv(t, m)
	want := plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, st.PackageSHA256)
	body := e.get(RoleAdmin, "/integrations/demo/enable").Body.String()
	if !strings.Contains(body, `name="consent_digest" value="`+want+`"`) {
		t.Fatalf("consent form lacks the digest:\n%s", body)
	}
	if rr := e.post(RoleAdmin, "/integrations/demo/enable", map[string][]string{"consent_digest": {want}}); rr.Code != http.StatusSeeOther {
		t.Fatalf("status %d", rr.Code)
	}
	if len(m.enabled) != 1 || m.enabled[0].ConsentDigest != want {
		t.Fatalf("enable request: %+v", m.enabled)
	}
}
