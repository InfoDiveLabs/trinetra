package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func channelsPluginStatus(id, name string, state plugin.State, kinds ...manifest.ChannelDecl) plugin.Status {
	var st plugin.Status
	st.ID, st.State, st.Running = id, state, state == plugin.StateEnabled
	st.Granted = []manifest.Permission{manifest.PermAlertsDeliver}
	st.Manifest = manifest.Manifest{ID: id, Name: name, Contributes: manifest.Contributes{Channels: kinds}}
	return st
}

var teamsKind = manifest.ChannelDecl{Kind: "teams", Title: "Microsoft Teams", Fields: []manifest.ChannelField{
	{Key: "url", Title: "Webhook URL", Secret: true, Required: true, Description: "Incoming webhook address"},
	{Key: "room", Title: "Room name"},
}}

func TestChannelsFormListsPluginKinds(t *testing.T) {
	d, _, _ := configTestDeps(t)
	ungranted := channelsPluginStatus("nogrant", "No grant", plugin.StateEnabled, manifest.ChannelDecl{Kind: "silent", Title: "Silent"})
	ungranted.Granted = nil
	m := newFakeManager(
		channelsPluginStatus("channels", "Channels", plugin.StateEnabled, teamsKind),
		channelsPluginStatus("off", "Off plugin", plugin.StateInstalled, manifest.ChannelDecl{Kind: "ghost", Title: "Ghost"}),
		ungranted,
	)
	d.Plugins = func() plugin.Manager { return m }
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/channels")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	body := rr.Body.String()
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	for _, want := range []string{`value="plugin:channels/teams"`, "Microsoft Teams", "Webhook URL", "Room name",
		`name="pset.channels.teams.url"`, `name="pset.channels.teams.room"`, "Incoming webhook address"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "plugin:off/ghost") || strings.Contains(body, "Ghost") {
		t.Error("a disabled plugin's channel kind is offered")
	}
	if strings.Contains(body, "plugin:nogrant/silent") {
		t.Error("a plugin without alerts.deliver is offered as a channel")
	}
}

func TestChannelsAddPluginKindStoresDeclaredSettings(t *testing.T) {
	d, cfg, _ := configTestDeps(t)
	m := newFakeManager(channelsPluginStatus("channels", "Channels", plugin.StateEnabled, teamsKind))
	d.Plugins = func() plugin.Manager { return m }
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)
	rr := postForm(h, "/channels", url.Values{
		"name": {"ops-teams"}, "type": {"plugin:channels/teams"}, "enabled": {"1"},
		"pset.channels.teams.url": {"https://hook"}, "pset.channels.teams.room": {"ops"}, "settings.bogus": {"x"},
	}, cookie, csrf)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	cc, ok := (*cfg).GetChannel("ops-teams")
	if !ok || cc.Type != "plugin:channels/teams" || cc.Settings["url"] != "https://hook" || cc.Settings["room"] != "ops" {
		t.Fatalf("%+v ok=%v", cc, ok)
	}
	if _, has := cc.Settings["bogus"]; has {
		t.Error("undeclared setting stored")
	}
}

func TestChannelsEditMasksPluginSecretFields(t *testing.T) {
	d, cfg, _ := configTestDeps(t)
	m := newFakeManager(channelsPluginStatus("channels", "Channels", plugin.StateEnabled, teamsKind))
	d.Plugins = func() plugin.Manager { return m }
	(*cfg).AddChannel(config.ChannelConfig{Name: "ops-teams", Type: "plugin:channels/teams", Enabled: true, Settings: map[string]string{"url": "https://secret-hook", "room": "ops"}})
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/channels")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	body := rr.Body.String()
	if strings.Contains(body, "secret-hook") {
		t.Error("secret field value leaked into the page")
	}
	if !strings.Contains(body, `value="ops"`) {
		t.Error("non-secret field value missing")
	}
}
