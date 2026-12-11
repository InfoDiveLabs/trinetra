package web

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func connected(id, name string) plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name = id, id, name
	st.Health.Connected = true
	st.Isolation = "namespaces-root"
	return st
}

func TestIntegrationsPendingUpdateGetsOneBadgeAndOneButton(t *testing.T) {
	st := connected("demo", "Demo Plugin")
	st.UpdateAvailable = "1.3.0"
	st.Pending = &plugin.PendingUpdate{Version: "1.3.0", Manifest: st.Manifest, Trust: plugin.TrustVerified}
	body := newPluginEnv(t, newFakeManager(st)).get(RoleAdmin, "/integrations").Body.String()
	if n := strings.Count(body, "Update 1.3.0 needs review"); n != 1 {
		t.Errorf("review badge count = %d", n)
	}
	for _, bad := range []string{"Update available", "Update to 1.3.0", "awaits review"} {
		if strings.Contains(body, bad) {
			t.Errorf("a pending update still shows %q", bad)
		}
	}
	if n := strings.Count(body, "Review update"); n != 1 {
		t.Errorf("Review update buttons = %d", n)
	}
}

func TestIntegrationsListLeadsWithWhatNeedsAttention(t *testing.T) {
	ok := connected("alpha", "Alpha")
	bad := connected("zulu", "Zulu")
	bad.Health.Status.State = "error"
	deg := connected("yankee", "Yankee")
	deg.Health.Status.State = "degraded"
	pend := connected("xray", "Xray")
	pend.Pending = &plugin.PendingUpdate{Version: "2.0.0", Manifest: pend.Manifest, Trust: plugin.TrustVerified}
	body := newPluginEnv(t, newFakeManager(ok, bad, deg, pend)).get(RoleAdmin, "/integrations").Body.String()
	last := -1
	for _, name := range []string{"Zulu", "Yankee", "Xray", "Alpha"} {
		i := strings.Index(body, "<b>"+name+"</b>")
		if i < last {
			t.Fatalf("%s is out of attention order", name)
		}
		last = i
	}
}

func TestIntegrationsCardsShowOnlyWhatIsNotTheDefault(t *testing.T) {
	body := newPluginEnv(t, newFakeManager(connected("demo", "Demo Plugin"))).get(RoleAdmin, "/integrations").Body.String()
	for _, bad := range []string{`>enabled<`, `>healthy<`, "isolation:", ">Open<"} {
		if strings.Contains(body, bad) {
			t.Errorf("an ordinary card still shows %q", bad)
		}
	}
	if !strings.Contains(body, "Verified") {
		t.Error("the trust badge went missing")
	}
}

func TestIntegrationPageLeadsWithSettingsAndFoldsTheInternals(t *testing.T) {
	st := connected("demo", "Demo Plugin")
	st.UpdateAvailable = "1.3.0"
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	about := strings.Index(body, `<details class="panel" id="plugin-about">`)
	if about < 0 {
		t.Fatal("no About this plugin section")
	}
	for _, id := range []string{`id="plugin-settings"`, `id="plugin-alert-rules"`, `id="plugin-push"`} {
		if i := strings.Index(body, id); i >= 0 && i > about {
			t.Errorf("%s sits below the permissions and logs", id)
		}
	}
	for _, inside := range []string{"Permissions", "Recent logs", "Isolation: namespaces-root", "Remove this plugin"} {
		if i := strings.Index(body, inside); i < about {
			t.Errorf("%q should be folded under About this plugin", inside)
		}
	}
	if strings.Count(body, "Update to 1.3.0") != 1 {
		t.Error("the update is offered more than once")
	}
}
