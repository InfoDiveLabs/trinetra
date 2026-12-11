package web

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var wrapSlots = []struct {
	slot   manifest.Slot
	prefix string
}{
	{manifest.SlotDashboardPanel, `<div class="plugin-panel"><div class="plugin-panel-head"><span class="eyebrow">Title s</span><span class="note">Plugin demo</span></div>`},
	{manifest.SlotHostSection, `<div class="section-label"><span class="eyebrow">Title s</span></div>`},
	{manifest.SlotContainerSection, `<div class="section-label"><span class="eyebrow">Title s</span></div>`},
	{manifest.SlotAlertSection, `<div class="section-label"><span class="eyebrow">Title s</span></div>`},
}

func wrapEnv(t *testing.T, widgets func() []protocol.Widget) (*pluginEnv, *fakeManager) {
	t.Helper()
	st := statusNamed("demo")
	st.Granted = append(st.Granted, manifest.PermAlertsRead)
	st.GrantedPlacements = []string{"section alert s"}
	m := newFakeManager(st)
	for _, w := range wrapSlots {
		m.offers = append(m.offers, offer("demo", w.slot, "s", manifest.RoleViewer))
	}
	m.offers = append(m.offers, offer("demo", manifest.SlotContainerAction, "s", manifest.RoleViewer))
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: widgets()}, nil
	}
	return newPluginEnv(t, m), m
}

func wrapURL(slot manifest.Slot) string {
	return "/plugins/slot?slot=" + string(slot) + "&plugin=demo&slot_id=s&container=web&alert=k&wrap=1"
}

func TestEmptySlotRemovesWrapper(t *testing.T) {
	var ws []protocol.Widget
	e, _ := wrapEnv(t, func() []protocol.Widget { return ws })
	for _, w := range append(wrapSlots, struct {
		slot   manifest.Slot
		prefix string
	}{manifest.SlotContainerAction, ""}) {
		code, body := fragment(t, e, RoleViewer, wrapURL(w.slot))
		if code != 200 || body != "" {
			t.Errorf("%s empty: %d %q", w.slot, code, body)
		}
	}
	ws = []protocol.Widget{statW("ONE")}
	for _, w := range wrapSlots {
		_, body := fragment(t, e, RoleViewer, wrapURL(w.slot))
		if !strings.HasPrefix(body, w.prefix) || !strings.Contains(body, `class="plugin-slot"`) || !strings.Contains(body, "ONE") {
			t.Errorf("%s wrapped:\n%s", w.slot, body)
		}
	}
	_, body := fragment(t, e, RoleViewer, wrapURL(manifest.SlotContainerAction))
	if !strings.HasPrefix(body, `<div class="plugin-slot"`) || strings.Contains(body, "Title s") {
		t.Errorf("container.action wrapped: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, "/plugins/slot?slot=host.section&plugin=demo&slot_id=s")
	if !strings.HasPrefix(body, `<div class="plugin-slot"`) {
		t.Errorf("without wrap the slot alone is returned: %s", body)
	}
}

func TestWrapLabelsAreEscaped(t *testing.T) {
	m := newFakeManager(statusNamed("demo"))
	o := offer("demo", manifest.SlotDashboardPanel, "s", manifest.RoleViewer)
	o.Title, o.PluginName = "<b>T</b>", "<i>P</i>"
	h := offer("demo", manifest.SlotHostSection, "s", manifest.RoleViewer)
	h.Title = "<b>H</b>"
	m.offers = []plugin.SlotOffer{o, h}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("1")}}, nil
	}
	e := newPluginEnv(t, m)
	for _, s := range []manifest.Slot{manifest.SlotDashboardPanel, manifest.SlotHostSection} {
		_, body := fragment(t, e, RoleViewer, wrapURL(s))
		if strings.Contains(body, "<b>") || strings.Contains(body, "<i>") {
			t.Errorf("%s label not escaped: %s", s, body)
		}
	}
}

func TestHostSectionHasHostLabel(t *testing.T) {
	m := newFakeManager(statusNamed("demo"))
	o := offer("demo", manifest.SlotHostSection, "g", manifest.RoleViewer)
	o.Title = "GPUs"
	m.offers = []plugin.SlotOffer{o}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("2")}}, nil
	}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=host.section&plugin=demo&slot_id=g&wrap=1")
	if !strings.HasPrefix(body, `<div class="section-label"><span class="eyebrow">GPUs</span>`) {
		t.Errorf("host section label: %s", body)
	}
}

func TestPlaceholdersSwapOuterHTML(t *testing.T) {
	m := newFakeManager(statusNamed("demo"))
	m.offers = []plugin.SlotOffer{
		offer("demo", manifest.SlotHostSection, "hs", manifest.RoleViewer),
		offer("demo", manifest.SlotDashboardPanel, "dp", manifest.RoleViewer),
		offer("demo", manifest.SlotContainerSection, "cs", manifest.RoleViewer),
		offer("demo", manifest.SlotContainerAction, "ca", manifest.RoleViewer),
	}
	e := newPluginEnv(t, m)
	e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"demo/dp"}})
	re := regexp.MustCompile(`<div[^>]*hx-get="[^"]*slot=([a-z.]+)[^"]*"[^>]*>`)
	for _, page := range []string{"/", "/host", "/plugins/slot?slot=container.section&container=web", "/plugins/slot?slot=container.action&container=web"} {
		_, body := fragment(t, e, RoleViewer, page)
		tags := re.FindAllString(body, -1)
		if len(tags) == 0 {
			t.Errorf("%s: no placeholder", page)
		}
		for _, tag := range tags {
			if !strings.Contains(tag, "wrap=1") || !strings.Contains(tag, `hx-swap="outerHTML"`) || !strings.Contains(tag, `hx-trigger="load"`) {
				t.Errorf("%s placeholder: %s", page, tag)
			}
		}
		if strings.Contains(body, "Title ") && page != "/" {
			t.Errorf("%s: placeholder carries a label; the wrapper response writes it: %s", page, body)
		}
	}
	if len(m.renders) != 0 {
		t.Error("placeholders called a plugin")
	}
	_, dash := fragment(t, e, RoleViewer, "/")
	if strings.Contains(dash, `<span class="eyebrow">Title dp</span>`) {
		t.Error("dashboard placeholder must not carry the panel head")
	}
}

func setupNav(t *testing.T, state string) *pluginEnv {
	t.Helper()
	m := newFakeManager(statusNamed("demo"))
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotNavPage, "main", manifest.RoleViewer)}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{State: state}, nil
	}
	return newPluginEnv(t, m)
}

func TestNavPageEmptyStates(t *testing.T) {
	const u = "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main"
	_, body := fragment(t, setupNav(t, ""), RoleViewer, u)
	if !strings.Contains(body, "Nothing to show yet.") || strings.Contains(body, "not set up") {
		t.Errorf("plain empty: %s", body)
	}
	e := setupNav(t, "unconfigured")
	_, body = fragment(t, e, RoleAdmin, u)
	if !strings.Contains(body, "Plugin demo is not set up yet") || !strings.Contains(body, `href="/integrations/demo"`) || !strings.Contains(body, "Open settings") {
		t.Errorf("admin unconfigured: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, u)
	if !strings.Contains(body, "Plugin demo is not set up yet") || strings.Contains(body, "/integrations/") || strings.Contains(body, "Open settings") {
		t.Errorf("viewer unconfigured: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, u+"&wrap=1")
	if !strings.Contains(body, "not set up yet") {
		t.Errorf("nav.page ignores wrap: %s", body)
	}
}

func TestNavPageEmptyStateEscapesName(t *testing.T) {
	st := statusNamed("demo")
	st.Manifest.Name = "<script>x</script>"
	m := newFakeManager(st)
	o := offer("demo", manifest.SlotNavPage, "main", manifest.RoleViewer)
	o.PluginName = st.Manifest.Name
	m.offers = []plugin.SlotOffer{o}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{State: "unconfigured"}, nil
	}
	_, body := fragment(t, newPluginEnv(t, m), RoleAdmin, "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main")
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;x&lt;/script&gt; is not set up yet") {
		t.Errorf("name not escaped: %s", body)
	}
}

func TestErrorCardStillShown(t *testing.T) {
	m := newFakeManager(statusNamed("perr"), statusNamed("ptime"))
	m.offers = []plugin.SlotOffer{
		offer("perr", manifest.SlotHostSection, "s", manifest.RoleViewer),
		offer("ptime", manifest.SlotDashboardPanel, "s", manifest.RoleViewer),
	}
	m.delay["ptime/s"] = 3 * time.Second
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		if r.PluginID == "perr" {
			return protocol.RenderResult{}, errors.New("kaboom")
		}
		return protocol.RenderResult{}, nil
	}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=host.section&plugin=perr&slot_id=s&wrap=1")
	if !strings.HasPrefix(body, `<div class="section-label"><span class="eyebrow">Title s</span></div>`) || !strings.Contains(body, "plugin-error") || !strings.Contains(body, "failed") {
		t.Errorf("error: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, "/plugins/slot?slot=dashboard.panel&plugin=ptime&slot_id=s&wrap=1")
	if !strings.HasPrefix(body, `<div class="plugin-panel"><div class="plugin-panel-head">`) || !strings.Contains(body, "timed out") {
		t.Errorf("timeout: %s", body)
	}
}

func TestRefusedOnlySlotIsNotEmpty(t *testing.T) {
	e, _ := wrapEnv(t, func() []protocol.Widget {
		return []protocol.Widget{{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{Links: []protocol.Link{{Label: "x", URL: "javascript:alert(1)"}}}}}
	})
	_, body := fragment(t, e, RoleViewer, wrapURL(manifest.SlotHostSection))
	if body == "" || !strings.Contains(body, "refused") {
		t.Errorf("refused widgets must still show: %q", body)
	}
}

func TestPluginsBandHiddenWhenAllEmpty(t *testing.T) {
	b, err := os.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), ".plugin-band:has(>.plugin-panels):not(:has(.plugin-panel)){display:none}") {
		t.Error("style.css must hide the Plugins band when its grid has no panel left")
	}
	m := newFakeManager(statusNamed("demo"))
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotDashboardPanel, "dp", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"demo/dp"}})
	_, dash := fragment(t, e, RoleViewer, "/")
	re := regexp.MustCompile(`(?s)<section class="plugin-band">\s*<div class="section-label"><span class="eyebrow">Plugins</span>.*?<div class="grid g-2 plugin-panels">\s*<div class="plugin-panel"[^>]*hx-get=`)
	if !re.MatchString(dash) {
		t.Errorf("dashboard band markup:\n%s", dash[strings.Index(dash, "Plugins")-200:])
	}
}

func TestSlotTitlesRefuseBidi(t *testing.T) {
	m := newFakeManager(statusNamed("demo"))
	o := offer("demo", manifest.SlotDashboardPanel, "s", manifest.RoleViewer)
	o.Title, o.PluginName = "Pay‮meNOW", "Demo\u0085"
	n := offer("demo", manifest.SlotNavPage, "page", manifest.RoleViewer)
	n.Title = "Pa⁦ge"
	m.offers = []plugin.SlotOffer{o, n}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("1")}}, nil
	}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, wrapURL(manifest.SlotDashboardPanel))
	if !strings.HasPrefix(body, `<div class="plugin-panel"><div class="plugin-panel-head"><span class="eyebrow">s</span><span class="note">demo</span>`) {
		t.Errorf("panel head: %s", body)
	}
	_, list := fragment(t, e, RoleViewer, "/plugins/slot?slot=dashboard.panel")
	mustContain(t, list, "Loading demo")
	page := e.get(RoleViewer, "/p/demo/page").Body.String()
	for _, doc := range []string{body, list, page} {
		mustNotContain(t, doc, "‮", "\u0085", "⁦")
	}
	mustContain(t, page, `aria-label="page"`)
}

func TestSlotPlaceholdersNameThePlugin(t *testing.T) {
	m := newFakeManager(statusNamed("demo"))
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotContainerSection, "s", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	_, list := fragment(t, e, RoleViewer, "/plugins/slot?slot=container.section&container=web")
	mustContain(t, list, `data-plugin-name="`)
}
