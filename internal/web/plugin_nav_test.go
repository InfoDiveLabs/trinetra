package web

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type navGroup struct {
	Heading string
	Labels  []string
	Icons   []string
}

var navTokenRE = regexp.MustCompile(`<div class="grp eyebrow">([^<]*)</div>|<a href="[^"]*"[^>]*aria-label="([^"]*)"><span class="ic">(<svg[^>]*>.*?</svg>)?</span>`)

func sidebarGroups(t *testing.T, body string) []navGroup {
	t.Helper()
	i := strings.Index(body, `<nav class="nav">`)
	if i < 0 {
		t.Fatal("no sidebar nav")
	}
	nav := body[i : i+strings.Index(body[i:], "</nav>")]
	var out []navGroup
	for _, m := range navTokenRE.FindAllStringSubmatch(nav, -1) {
		if m[1] != "" {
			out = append(out, navGroup{Heading: html.UnescapeString(m[1])})
			continue
		}
		g := &out[len(out)-1]
		g.Labels = append(g.Labels, html.UnescapeString(m[2]))
		g.Icons = append(g.Icons, m[3])
	}
	return out
}

func navGroupOf(t *testing.T, gs []navGroup, heading string) navGroup {
	t.Helper()
	for _, g := range gs {
		if g.Heading == heading {
			return g
		}
	}
	t.Fatalf("no %q heading in %+v", heading, gs)
	return navGroup{}
}

func navOffer(id, slotID, title, section, icon string, order int) plugin.SlotOffer {
	o := offer(id, manifest.SlotNavPage, slotID, manifest.RoleViewer)
	o.Title, o.Section, o.Icon, o.Order = title, section, icon, order
	return o
}

func tail(l []string, n int) []string {
	if len(l) < n {
		return l
	}
	return l[len(l)-n:]
}

func TestNavSectionsAndIcons(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{
		navOffer("noise", "noise", "Noise", "monitor", "bell", 10),
		navOffer("uptime", "checks", "Checks", "monitor", "nope", 5),
		navOffer("assets", "assets", "Assets", "settings", "server", 0),
		navOffer("slo", "slo", "SLO", "plugins", "target", 0),
	}
	e := newPluginEnv(t, m)
	gs := sidebarGroups(t, e.get(RoleAdmin, "/alerts").Body.String())

	mon := navGroupOf(t, gs, "Monitor")
	if got := tail(mon.Labels, 2); fmt.Sprint(got) != "[Checks Noise]" {
		t.Errorf("Monitor ends with %v, want [Checks Noise]: %v", got, mon.Labels)
	}
	if mon.Labels[0] != "Dashboard" {
		t.Errorf("core entries do not come first: %v", mon.Labels)
	}
	set := navGroupOf(t, gs, "Settings")
	if got := tail(set.Labels, 1); fmt.Sprint(got) != "[Assets]" {
		t.Errorf("Settings ends with %v, want [Assets]", got)
	}
	pl := navGroupOf(t, gs, "Plugins")
	if fmt.Sprint(pl.Labels) != "[SLO]" {
		t.Errorf("Plugins = %v, want [SLO]", pl.Labels)
	}
	if want := icon("bell"); !strings.Contains(mon.Icons[len(mon.Icons)-1], string(want)[strings.Index(string(want), ">")+1:len(want)-6]) {
		t.Errorf("Noise did not get the bell icon: %s", mon.Icons[len(mon.Icons)-1])
	}
	if want := string(icon("plug")); mon.Icons[len(mon.Icons)-2] != want {
		t.Errorf("an unknown icon did not fall back to plug: %s", mon.Icons[len(mon.Icons)-2])
	}
}

func TestNavCapsFourPerHeading(t *testing.T) {
	m := newFakeManager()
	for i, n := range []string{"zulu", "alpha", "echo", "bravo", "delta", "charlie"} {
		order := 10
		if i == 0 {
			order = 5
		}
		m.offers = append(m.offers, navOffer("p"+n, n, strings.ToUpper(n[:1])+n[1:], "monitor", "", order))
	}
	e := newPluginEnv(t, m)
	gs := sidebarGroups(t, e.get(RoleAdmin, "/alerts").Body.String())
	mon := navGroupOf(t, gs, "Monitor")
	if got := fmt.Sprint(tail(mon.Labels, 4)); got != "[Zulu Alpha Bravo Charlie]" {
		t.Errorf("Monitor ends with %s, want [Zulu Alpha Bravo Charlie]", got)
	}
	if pl := navGroupOf(t, gs, "Plugins"); fmt.Sprint(pl.Labels) != "[Delta Echo]" {
		t.Errorf("Plugins = %v, want [Delta Echo] (order, then name)", pl.Labels)
	}
}

func TestNavHeadingGoneFallsToPlugins(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{navOffer("assets", "assets", "Assets", "settings", "server", 0)}
	e := newPluginEnv(t, m)
	gs := sidebarGroups(t, e.get(RoleViewer, "/alerts").Body.String())
	for _, g := range gs {
		if g.Heading == "Settings" {
			t.Fatalf("a viewer sees a Settings heading: %+v", gs)
		}
	}
	if pl := navGroupOf(t, gs, "Plugins"); fmt.Sprint(pl.Labels) != "[Assets]" {
		t.Errorf("Plugins = %v, want [Assets]", pl.Labels)
	}
}

func TestNavIconsResolve(t *testing.T) {
	for _, n := range []string{"bell", "mail", "clock", "globe", "server", "trending-up", "target", "file-text", "wallet"} {
		if _, ok := navIcons[n]; !ok || icon(n) == icon("plug") || icon(n) == "" {
			t.Errorf("nav icon %q does not resolve", n)
		}
	}
}

func TestNavScrollsAboveFooter(t *testing.T) {
	b, err := assetsFS.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	rule := func(sel string) string {
		i := strings.Index(css, sel)
		if i < 0 {
			t.Fatalf("no %q rule", sel)
		}
		return css[i : i+strings.Index(css[i:], "}")]
	}
	side := rule("\n.side{")
	if !strings.Contains(side, "display:flex") || !strings.Contains(side, "flex-direction:column") || !strings.Contains(side, "height:100vh") {
		t.Errorf(".side is not a fixed-height flex column: %s", side)
	}
	nav := rule("\n.nav{")
	for _, want := range []string{"overflow-y:auto", "min-height:0", "flex:1 1 auto"} {
		if !strings.Contains(nav, want) {
			t.Errorf(".nav missing %q: %s", want, nav)
		}
	}
	if !strings.Contains(rule("\n.side .foot{"), "flex:none") {
		t.Error("the user footer can shrink under the nav")
	}
}

func TestNavPageAbsentForRoleWhateverTheHeading(t *testing.T) {
	m := newFakeManager()
	o := navOffer("assets", "assets", "Assets", "settings", "server", 0)
	o.MinRole = manifest.RoleAdmin
	m.offers = []plugin.SlotOffer{o}
	e := newPluginEnv(t, m)
	body := e.get(RoleViewer, "/alerts").Body.String()
	if strings.Contains(body, "/p/assets/assets") {
		t.Error("a viewer's sidebar links an admin-only page")
	}
	if rr := e.get(RoleViewer, "/p/assets/assets"); rr.Code != 404 {
		t.Errorf("viewer GET of an admin page: %d, want 404", rr.Code)
	}
	if !strings.Contains(e.get(RoleAdmin, "/alerts").Body.String(), "/p/assets/assets") {
		t.Error("the admin lost the page")
	}
}

func TestNavServerAndFileTextIconsAreDistinct(t *testing.T) {
	if navIcons["server"] == navIcons["fleet"] || navIcons["file-text"] == navIcons["file"] {
		t.Error("server or file-text repeats a core icon")
	}
}
