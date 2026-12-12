package web

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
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

func TestDisabledPluginPageSaysItIsTurnedOff(t *testing.T) {
	st := connected("uptime", "Uptime")
	st.State = plugin.StateInstalled
	st.Manifest.Contributes.Slots = demoStatus().Manifest.Contributes.Slots
	e := newPluginEnv(t, newFakeManager(st))
	rr := e.get(RoleAdmin, "/p/uptime/main")
	body := rr.Body.String()
	if !strings.Contains(body, "Uptime is turned off") || !strings.Contains(body, `href="/integrations/uptime"`) {
		t.Errorf("no way back to switch it on:\n%s", body)
	}
	if strings.Contains(body, "no such page") {
		t.Error("a disabled plugin page reads as missing")
	}
	chip := func(s string) string {
		const k = `<div style="font-size:12.5px">`
		i := strings.Index(s, k)
		if i < 0 {
			return ""
		}
		s = s[i+len(k):]
		return s[:strings.Index(s, "<")]
	}
	if want, got := chip(e.get(RoleAdmin, "/integrations").Body.String()), chip(body); want == "" || got != want {
		t.Errorf("sidebar user chip on the turned-off page = %q, want %q", got, want)
	}
	if v := e.get(RoleViewer, "/p/uptime/main").Body.String(); !strings.Contains(v, "Uptime is turned off") || strings.Contains(v, `href="/integrations/uptime"`) {
		t.Errorf("a viewer should be told to ask an admin, not linked to settings:\n%s", v)
	}
	if rr := e.get(RoleAdmin, "/p/nope/main"); !strings.Contains(rr.Body.String(), "Not found") || strings.Contains(rr.Body.String(), "turned off") {
		t.Error("an unknown plugin id must stay a plain 404")
	}
}

func TestDisabledPluginPageHonoursMinRole(t *testing.T) {
	st := connected("uptime", "Uptime")
	st.State = plugin.StateInstalled
	st.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "main", Title: "Uptime", MinRole: manifest.RoleAdmin}}
	e := newPluginEnv(t, newFakeManager(st))
	if v := e.get(RoleViewer, "/p/uptime/main").Body.String(); strings.Contains(v, "turned off") {
		t.Errorf("a viewer learns an admin-only page exists:\n%s", v)
	}
	if a := e.get(RoleAdmin, "/p/uptime/main").Body.String(); !strings.Contains(a, "Uptime is turned off") {
		t.Errorf("admin lost the turned-off page:\n%s", a)
	}
}

func TestNotFoundAndDeniedUseLineIconsNotEmoji(t *testing.T) {
	e := newPluginEnv(t, newFakeManager())
	for _, path := range []string{"/p/nope/main", "/users"} {
		role := RoleAdmin
		if path == "/users" {
			role = RoleViewer
		}
		body := e.get(role, path).Body.String()
		if strings.ContainsAny(body, "🔍⛔") {
			t.Errorf("%s still uses an emoji", path)
		}
		if !strings.Contains(body, `class="denied"`) && !strings.Contains(body, `panel denied`) {
			t.Errorf("%s is not the denied/not-found panel", path)
		}
	}
}

func TestPluginPageSubtitleDoesNotRepeatTheTitle(t *testing.T) {
	st := connected("proxmox", "Proxmox")
	st.Manifest.Description = "Nodes, guests and backups of a Proxmox cluster."
	m := newFakeManager(st)
	m.offers = []plugin.SlotOffer{navOffer("proxmox", "cluster", "Proxmox", "monitor", "", 0), navOffer("proxmox", "other", "Cluster", "monitor", "", 1)}
	m.offers[0].PluginName, m.offers[1].PluginName = "Proxmox", "Proxmox"
	e := newPluginEnv(t, m)
	same := e.get(RoleAdmin, "/p/proxmox/cluster").Body.String()
	if !strings.Contains(same, "<p>Nodes, guests and backups of a Proxmox cluster.</p>") || strings.Contains(same, "<p>Proxmox</p>") {
		t.Errorf("subtitle repeats the title:\n%s", same[strings.Index(same, "<h1>"):][:200])
	}
	other := e.get(RoleAdmin, "/p/proxmox/other").Body.String()
	if !strings.Contains(other, "<p>Proxmox</p>") {
		t.Error("a differently named page should still say which plugin it is from")
	}
}
