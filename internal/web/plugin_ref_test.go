package web

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func statusWithNavPage(id, page string) plugin.Status {
	var st plugin.Status
	st.ID = id
	st.Manifest = manifest.Manifest{ID: id, Name: id,
		Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: page, Title: "Checks"}}}}
	return st
}

func TestResolveRef(t *testing.T) {
	st := statusWithNavPage("uptime", "checks")
	cases := []struct {
		ref, prefix, href string
		external, ok      bool
	}{
		{"trinetra:settings", "", "/integrations/uptime", false, true},
		{"trinetra:settings", "/n/abc", "/integrations/uptime", false, true},
		{"trinetra:page/checks", "/n/abc", "/n/abc/p/uptime/checks", false, true},
		{"trinetra:page/checks", "", "/p/uptime/checks", false, true},
		{"trinetra:page/other", "", "", false, false},
		{"trinetra:page/checks?check=db1", "", "/p/uptime/checks?check=db1", false, true},
		{"trinetra:page/checks?check=db1", "/n/abc", "/n/abc/p/uptime/checks?check=db1", false, true},
		{"trinetra:page/checks?check=a b%26c%3D1%23", "", "/p/uptime/checks?check=a+b%26c%3D1%23", false, true},
		{"trinetra:page/other?check=db1", "", "", false, false},
		{"trinetra:page/checks?check=db1&x=2", "", "", false, false},
		{"trinetra:core/monitoring", "", "/monitoring", false, true},
		{"trinetra:core/monitoring", "/n/abc", "/n/abc/monitoring", false, true},
		{"trinetra:core/container?name=web 1", "", "/monitoring?container=web+1", false, true},
		{"trinetra:core/alert?key=a/b", "", "/alerts?alert=a%2Fb", false, true},
		{"trinetra:core/alert?key=a%26x%3D1", "", "/alerts?alert=a%26x%3D1", false, true},
		{"trinetra:core/alerts", "", "/alerts", false, true},
		{"trinetra:core/errors", "", "/errors", false, true},
		{"trinetra:core/error?id=ab12", "", "/errors/ab12", false, true},
		{"trinetra:core/error?id=a/b", "", "", false, false},
		{"trinetra:core/error?id=crash/x", "/n/abc", "", false, false},
		{"trinetra:core/error?id=a%2Fb", "/n/abc", "", false, false},
		{"trinetra:core/host", "/n/abc", "/n/abc/host", false, true},
		{"trinetra:core/history", "", "/history", false, true},
		{"trinetra:core/fleet", "/n/abc", "/fleet", false, true},
		{"trinetra:core/notifications", "/n/abc", "/channels", false, true},
		{"trinetra:core/users", "", "", false, false},
		{"trinetra:core/alert?key=a&x=1", "", "", false, false},
		{"/logout", "", "", false, false},
		{"//evil.example", "", "", false, false},
		{"javascript:alert(1)", "", "", false, false},
		{"JavaScript:alert(1)", "", "", false, false},
		{"data:text/html,x", "", "", false, false},
		{"http://example.com/x", "", "", false, false},
		{"trinetra:core/alert?key=" + strings.Repeat("a", protocol.MaxLinkURL), "", "", false, false},
		{"https://example.com/" + strings.Repeat("a", protocol.MaxLinkURL), "", "", false, false},
		{"https://example.com/x", "", "https://example.com/x", true, true},
	}
	for _, c := range cases {
		got, err := resolveRef(c.ref, st, c.prefix)
		if !c.ok {
			var lr linkRefusal
			if err == nil || !errors.As(err, &lr) {
				t.Errorf("%.60q: %+v, %v; want a linkRefusal", c.ref, got, err)
			}
			continue
		}
		if err != nil || got.Href != c.href || got.External != c.external {
			t.Errorf("%.60q prefix %q: %+v %v; want %q external %v", c.ref, c.prefix, got, err, c.href, c.external)
		}
	}
	if got, _ := resolveRef("https://example.com/x", st, ""); got.Host != "example.com" {
		t.Errorf("external host %q", got.Host)
	}
}

func TestCoreRefTableMatchesProtocol(t *testing.T) {
	for _, name := range protocol.CoreRefNames() {
		if _, ok := coreRefPaths[name]; !ok {
			t.Errorf("protocol core ref %q has no host path", name)
		}
	}
	for name := range coreRefPaths {
		if _, ok := protocol.CoreRefKey(name); !ok {
			t.Errorf("host path %q is not a protocol core ref", name)
		}
	}
}
