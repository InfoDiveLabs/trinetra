package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

var builtinChannelTypeNames = []string{"telegram", "email", "webhook", "slack", "discord", "ntfy", "gotify"}

func TestChannelTypesCoverEveryBuiltin(t *testing.T) {
	got := map[string]bool{}
	for _, ct := range channelTypes {
		got[ct.Value] = true
	}
	for _, want := range builtinChannelTypeNames {
		if !got[want] {
			t.Errorf("channelTypes lacks built-in type %q", want)
		}
		if _, ok := channelSettingKeys[want]; !ok {
			t.Errorf("channelSettingKeys lacks %q", want)
		}
	}
	if len(channelTypes) != len(builtinChannelTypeNames) {
		t.Errorf("channelTypes has %d entries, want %d", len(channelTypes), len(builtinChannelTypeNames))
	}
}

func TestChannelsAddFormOffersEveryBuiltinTypeWithFields(t *testing.T) {
	d, _, _ := configTestDeps(t)
	h := newHandler(d)
	req := seedSignedInRequest(t, newUserStore(d.StateDir), newSessionStore(d.StateDir), RoleAdmin, http.MethodGet, "/channels")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	body := rr.Body.String()
	start := strings.Index(body, `id="chanModal-new"`)
	if start < 0 {
		t.Fatal("no add modal")
	}
	modal := modalSlice(body, start)
	for _, typ := range builtinChannelTypeNames {
		if !strings.Contains(modal, `<option value="`+typ+`"`) {
			t.Errorf("add form has no <option> for %q", typ)
		}
		if !strings.Contains(modal, `data-cond="`+typ+`"`) {
			t.Errorf("add form has no settings block for %q", typ)
		}
	}
	for _, name := range []string{"settings.server", "settings.token", "settings.url"} {
		if !strings.Contains(modal, `name="`+name+`"`) {
			t.Errorf("add form has no %s input", name)
		}
	}
}

func TestChannelsAddReadsSettingsFromTheSelectedTypesBlock(t *testing.T) {
	cases := []struct {
		typ  string
		form url.Values
		want map[string]string
	}{
		{"discord", url.Values{"settings.url": {"", "", "https://discord.com/api/webhooks/1/x", ""}}, map[string]string{"url": "https://discord.com/api/webhooks/1/x"}},
		{"gotify", url.Values{"settings.server": {"", "https://gotify.example.com"}, "settings.token": {"", "", "apptok"}}, map[string]string{"server": "https://gotify.example.com", "token": "apptok"}},
		{"webhook", url.Values{"settings.url": {"", "https://example.com/hook"}}, map[string]string{"url": "https://example.com/hook"}},
	}
	for _, c := range cases {
		t.Run(c.typ, func(t *testing.T) {
			d, cfg, _ := configTestDeps(t)
			h := newHandler(d)
			users := newUserStore(d.StateDir)
			sessions := newSessionStore(d.StateDir)
			_, cookie, csrf := seedAdmin(t, "root", users, sessions)
			form := c.form
			form.Set("name", "ch-"+c.typ)
			form.Set("type", c.typ)
			form.Set("enabled", "1")
			form.Set("min_severity", "info")
			rr := postForm(h, "/channels", form, cookie, csrf)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
			}
			cc, ok := (*cfg).GetChannel("ch-" + c.typ)
			if !ok {
				t.Fatal("channel not added")
			}
			for k, v := range c.want {
				if cc.Settings[k] != v {
					t.Errorf("settings[%s] = %q, want %q (all: %+v)", k, cc.Settings[k], v, cc.Settings)
				}
			}
		})
	}
}
