package web

import (
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func statusNamed(id string) plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name = id, id, "Plugin "+id
	return st
}

func offer(id string, slot manifest.Slot, slotID string, role manifest.Role) plugin.SlotOffer {
	return plugin.SlotOffer{PluginID: id, PluginName: "Plugin " + id, Slot: slot, SlotID: slotID, Title: "Title " + slotID, MinRole: role}
}

func fragment(t *testing.T, e *pluginEnv, role Role, target string) (int, string) {
	t.Helper()
	rr := e.get(role, target)
	return rr.Code, rr.Body.String()
}

func TestBrokenSlotDoesNotBreakPage(t *testing.T) {
	m := newFakeManager(statusNamed("perr"), statusNamed("ptime"), statusNamed("pbad"), statusNamed("pgood"))
	m.offers = []plugin.SlotOffer{
		offer("perr", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
		offer("ptime", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
		offer("pbad", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
		offer("pgood", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
		offer("pgood", manifest.SlotNavPage, "x", manifest.RoleViewer),
	}
	m.delay["ptime/p"] = 3 * time.Second
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		switch r.PluginID {
		case "perr":
			return protocol.RenderResult{}, errors.New("kaboom")
		case "pbad":
			return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetStat}}}, nil
		}
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("GOODVALUE")}}, nil
	}
	e := newPluginEnv(t, m)
	cookie := seedSignedInRequest(t, e.users, e.sessions, RoleViewer, http.MethodGet, "/").Cookies()[0]
	do := func(target string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		e.h.ServeHTTP(rr, req)
		return rr.Code, rr.Body.String()
	}

	rr := e.postRaw(cookie, "/dashboard/panels", map[string][]string{
		"csrf_token": {csrfFor(t, e, cookie)},
		"panel":      {"perr/p", "ptime/p", "pbad/p", "pgood/p"},
	})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("save panels: %d %s", rr.Code, rr.Body.String())
	}

	code, page := do("/")
	if code != http.StatusOK || strings.Count(page, `hx-trigger="load"`) < 4 {
		t.Fatalf("dashboard shell: %d, placeholders=%d", code, strings.Count(page, `hx-trigger="load"`))
	}
	if len(m.renders) != 0 {
		t.Fatalf("page shell called a plugin synchronously: %d renders", len(m.renders))
	}
	code, page = do("/p/pgood/x")
	if code != http.StatusOK || !strings.Contains(page, `hx-trigger="load"`) || len(m.renders) != 0 {
		t.Fatalf("plugin page shell: %d renders=%d", code, len(m.renders))
	}

	want := map[string]string{"perr": "failed", "ptime": "timed out", "pbad": "returned an invalid view"}
	start := time.Now()
	for id, class := range want {
		code, body := do("/plugins/slot?slot=dashboard.panel&plugin=" + id + "&slot_id=p")
		if code != http.StatusOK || !strings.Contains(body, "plugin-error") || !strings.Contains(body, class) {
			t.Errorf("%s: %d %s", id, code, body)
		}
		if strings.Contains(body, "kaboom") {
			t.Errorf("%s leaked error text", id)
		}
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("fragments took %v", time.Since(start))
	}
	code, body := do("/plugins/slot?slot=dashboard.panel&plugin=pgood&slot_id=p")
	if code != http.StatusOK || !strings.Contains(body, "GOODVALUE") || strings.Contains(body, "plugin-error") {
		t.Errorf("good panel: %d %s", code, body)
	}
}

func csrfFor(t *testing.T, e *pluginEnv, c *http.Cookie) string {
	t.Helper()
	s, ok := e.sessions.Get(c.Value)
	if !ok {
		t.Fatal("no session")
	}
	return s.CSRF
}

func TestNavPageRoleFiltered(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.offers = []plugin.SlotOffer{
		offer("demo", manifest.SlotNavPage, "main", manifest.RoleViewer),
		offer("demo", manifest.SlotNavPage, "secret", manifest.RoleAdmin),
	}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, "/monitoring")
	if !strings.Contains(body, `href="/p/demo/main"`) || strings.Contains(body, "/p/demo/secret") || !strings.Contains(body, "Plugins") {
		t.Errorf("viewer nav wrong")
	}
	_, body = fragment(t, e, RoleAdmin, "/monitoring")
	if !strings.Contains(body, `href="/p/demo/secret"`) {
		t.Errorf("admin nav missing admin page")
	}
	if code, _ := fragment(t, e, RoleViewer, "/p/demo/secret"); code != http.StatusNotFound {
		t.Errorf("viewer on admin page = %d", code)
	}
	if code, body := fragment(t, e, RoleViewer, "/p/demo/main"); code != http.StatusOK || !strings.Contains(body, "Title main") {
		t.Errorf("page = %d", code)
	}
	if code, _ := fragment(t, e, RoleViewer, "/p/demo/nope"); code != http.StatusNotFound {
		t.Errorf("unknown page = %d", code)
	}
}

func TestDashboardPanelPickerPerUser(t *testing.T) {
	m := newFakeManager(statusNamed("a"), statusNamed("b"))
	m.offers = []plugin.SlotOffer{
		offer("a", manifest.SlotDashboardPanel, "one", manifest.RoleViewer),
		offer("b", manifest.SlotDashboardPanel, "two", manifest.RoleViewer),
	}
	e := newPluginEnv(t, m)
	body := e.get(RoleViewer, "/dashboard/panels").Body.String()
	if !strings.Contains(body, `value="a/one"`) || !strings.Contains(body, `value="b/two"`) {
		t.Fatalf("picker missing offers:\n%s", body)
	}
	rr := e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"a/one", "evil/x"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", rr.Code)
	}
	_, viewerDash := fragment(t, e, RoleViewer, "/")
	if !strings.Contains(viewerDash, "plugin=a") || strings.Contains(viewerDash, "plugin=b") || strings.Contains(viewerDash, "evil") {
		t.Errorf("viewer dashboard panels wrong")
	}
	_, adminDash := fragment(t, e, RoleAdmin, "/")
	if strings.Contains(adminDash, "plugin=a&amp;slot_id=one") || strings.Contains(adminDash, "slot_id=one") {
		t.Errorf("admin sees the viewer's panels")
	}
	p := filepath.Join(e.d.StateDir, "plugin_panels.json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("store file: %v %v", err, st)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), "viewer-user") || !strings.Contains(string(raw), "a/one") {
		t.Errorf("store content: %s", raw)
	}
	if rr := e.get(RoleViewer, "/dashboard/panels"); !strings.Contains(rr.Body.String(), "checked") {
		t.Error("saved choice not checked")
	}
}

func TestActionRequiresConfirmForMutating(t *testing.T) {
	m := newFakeManager(demoStatus())
	e := newPluginEnv(t, m)
	base := map[string][]string{"plugin": {"demo"}, "action": {"restart"}}
	rr := e.post(RoleAdmin, "/plugins/action", base)
	if rr.Code != http.StatusBadRequest || len(m.actions) != 0 {
		t.Fatalf("unconfirmed mutating: %d actions=%d", rr.Code, len(m.actions))
	}
	base["confirmed"] = []string{"1"}
	base["param.svc"] = []string{"nginx"}
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: "restarted <b>x</b>", Widgets: []protocol.Widget{statW("RESULTVAL")}}, nil
	}
	rr = e.post(RoleAdmin, "/plugins/action", base)
	if rr.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("confirmed: %d actions=%d", rr.Code, len(m.actions))
	}
	got := m.actions[0].Request
	if !got.Confirmed || got.Action != "restart" || got.Params["svc"] != "nginx" || got.User.Role != manifest.RoleAdmin {
		t.Errorf("request: %+v", got)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "restarted &lt;b&gt;x&lt;/b&gt;") || !strings.Contains(body, "RESULTVAL") {
		t.Errorf("result page: %s", body)
	}
	if rr := e.post(RoleResponder, "/plugins/action", base); rr.Code != http.StatusForbidden {
		t.Errorf("responder on admin action = %d", rr.Code)
	}
	if rr := e.post(RoleViewer, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"ping"}}); rr.Code != http.StatusOK {
		t.Errorf("viewer ping = %d", rr.Code)
	}
	if rr := e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"nope"}}); rr.Code != http.StatusNotFound {
		t.Errorf("undeclared action = %d", rr.Code)
	}
}

func TestActionAudited(t *testing.T) {
	m := newFakeManager(demoStatus())
	e := newPluginEnv(t, m)
	e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"ping"}})
	if strings.Contains(readAuditActions(t, e.d.StateDir), "plugin.action") {
		t.Error("non-mutating action audited")
	}
	e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"restart"}, "confirmed": {"1"}, "container": {"shop-web"}})
	if a := readAuditActions(t, e.d.StateDir); !strings.Contains(a, "plugin.action") || !strings.Contains(a, "demo") || !strings.Contains(a, "container shop-web") {
		t.Errorf("audit: %s", a)
	}
}

func TestActionErrorShowsGenericMessage(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, errors.New("LEAKY-INTERNAL")
	}
	e := newPluginEnv(t, m)
	rr := e.post(RoleViewer, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"ping"}})
	if strings.Contains(rr.Body.String(), "LEAKY-INTERNAL") {
		t.Error("plugin error text leaked")
	}
}

func TestFileDownloadHeaders(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.files["demo/report.csv"] = []byte("a,b\n1,2\n")
	e := newPluginEnv(t, m)
	rr := e.get(RoleViewer, "/plugins/demo/files/report.csv")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	h := rr.Header()
	if h.Get("Content-Disposition") != `attachment; filename="report.csv"` || h.Get("Content-Type") != "text/csv" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers: %v", h)
	}
	if rr.Body.String() != "a,b\n1,2\n" {
		t.Errorf("body %q", rr.Body.String())
	}
	if rr := e.get(RoleViewer, "/plugins/demo/files/missing.csv"); rr.Code != http.StatusNotFound {
		t.Errorf("missing = %d", rr.Code)
	}
	if rr := e.get(RoleViewer, "/plugins/demo/files/..%2Fx"); rr.Code == http.StatusOK {
		t.Errorf("traversal = %d", rr.Code)
	}
}

func TestCSPHeaderUnchanged(t *testing.T) {
	e := newPluginEnv(t, newFakeManager(demoStatus()))
	rr := e.get(RoleViewer, "/integrations")
	csp := rr.Header().Get("Content-Security-Policy")
	m := regexp.MustCompile(`'nonce-[A-Za-z0-9_-]+'`).ReplaceAllString(csp, "'nonce-N'")
	want := "default-src 'self'; script-src 'self' 'nonce-N'; style-src 'self' 'unsafe-inline'; img-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"
	if m != want {
		t.Errorf("CSP changed:\n got %s\nwant %s", m, want)
	}
	rr = e.get(RoleViewer, "/plugins/slot?slot=dashboard.panel")
	if rr.Header().Get("Content-Security-Policy") == "" {
		t.Error("fragment lacks CSP")
	}
}

func TestContainerDrawerUsesQueryEncoding(t *testing.T) {
	b, err := os.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i, j := strings.Index(s, "// ---- plugins: slot fragments"), strings.Index(s, "// ---- end plugins ----")
	if i < 0 || j < i {
		t.Fatal("plugin block markers missing")
	}
	block := s[i:j]
	if strings.Count(block, "encodeURIComponent") < 3 {
		t.Error("plugin block must encode container and slot names with encodeURIComponent")
	}
	if strings.Contains(block, "innerHTML") {
		t.Error("plugin block must not assign innerHTML")
	}
}

func TestContainerActionsMountInDrawerActionsRow(t *testing.T) {
	b, err := os.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, "swPluginContainerSlots(actionRow,body,d.name,d.state||'')") || !strings.Contains(s, "['container.action',actions]") {
		t.Error("container.action host must be appended to the drawer's Actions row")
	}
	if strings.Contains(s, "dh-actions") {
		t.Error("plugin actions are still placed in the sticky drawer header")
	}
}

func TestSlotEndpointListsPlaceholdersForContainerSlots(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotContainerSection, "cs", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	code, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=container.section&container="+url.QueryEscape("my app&x"))
	if code != http.StatusOK || !strings.Contains(body, "plugin=demo") || !strings.Contains(body, "container=my+app%26x") {
		t.Errorf("placeholders: %d %s", code, body)
	}
	if len(m.renders) != 0 {
		t.Error("placeholder listing called a plugin")
	}
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		if r.Request.Context.Container != "my app&x" {
			t.Errorf("container ctx %q", r.Request.Context.Container)
		}
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("1")}}, nil
	}
	fragment(t, e, RoleViewer, "/plugins/slot?slot=container.section&plugin=demo&slot_id=cs&container="+url.QueryEscape("my app&x"))
	if code, _ := fragment(t, e, RoleViewer, "/plugins/slot?slot=settings.form&plugin=demo&slot_id=x"); code != http.StatusBadRequest {
		t.Errorf("host-rendered slot = %d", code)
	}
}

func TestHostPageHasSectionPlaceholders(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotHostSection, "hs", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, "/host")
	if !strings.Contains(body, "slot=host.section") || len(m.renders) != 0 {
		t.Errorf("host sections missing or called synchronously")
	}
}

func TestActionBackPathStaysOnThisSite(t *testing.T) {
	cases := map[string]string{
		"":                               "/",
		"http://example.test/monitoring": "/monitoring",
		"http://example.test/n/abc/monitoring?x=1": "/n/abc/monitoring?x=1",
		"http://evil.test/monitoring":              "/",
		"http://example.test//evil.test/x":         "/",
		"http://example.test/plugins/action":       "/",
		"not a url %%":                             "/",
	}
	for ref, want := range cases {
		r := httptest.NewRequest(http.MethodPost, "http://example.test/plugins/action", nil)
		if ref != "" {
			r.Header.Set("Referer", ref)
		}
		if got := actionBackPath(r); got != want {
			t.Errorf("referer %q: back %q, want %q", ref, got, want)
		}
	}
}

func TestContainerSectionPlaceholderNamesThePlugin(t *testing.T) {
	m := newFakeManager(demoStatus())
	o := offer("demo", manifest.SlotContainerSection, "cs", manifest.RoleViewer)
	o.Title = "Resource <watch>"
	a := offer("demo", manifest.SlotContainerAction, "ca", manifest.RoleViewer)
	a.Title = "ActionTitle"
	m.offers = []plugin.SlotOffer{o, a}
	e := newPluginEnv(t, m)
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("1")}}, nil
	}
	_, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=container.section&container=web")
	if !strings.Contains(body, "Loading Plugin demo") {
		t.Errorf("section placeholder lacks the plugin name: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, "/plugins/slot?slot=container.section&plugin=demo&slot_id=cs&container=web&wrap=1")
	if !strings.Contains(body, `<span class="eyebrow">Resource &lt;watch&gt;</span>`) {
		t.Errorf("section lacks its label: %s", body)
	}
	_, body = fragment(t, e, RoleViewer, "/plugins/slot?slot=container.action&plugin=demo&slot_id=ca&container=web&wrap=1")
	if strings.Contains(body, "ActionTitle") {
		t.Errorf("action should not carry a section heading: %s", body)
	}
}

func TestDashboardPanelKeepsItsTitleAfterLoading(t *testing.T) {
	m := newFakeManager(statusNamed("a"))
	o := offer("a", manifest.SlotDashboardPanel, "one", manifest.RoleViewer)
	o.Title = "Uptime overview"
	m.offers = []plugin.SlotOffer{o}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("1")}}, nil
	}
	e := newPluginEnv(t, m)
	_, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=dashboard.panel&plugin=a&slot_id=one&wrap=1")
	title, slot := strings.Index(body, "Uptime overview"), strings.Index(body, `class="plugin-slot"`)
	if !strings.HasPrefix(body, `<div class="plugin-panel">`) || title < 0 || slot < 0 || title > slot {
		t.Errorf("wrapped panel must carry its title above the slot:\n%.400s", body)
	}
}

var hxGetRe = regexp.MustCompile(`hx-get="([^"]+)"`)

func navParams(t *testing.T, m *fakeManager, e *pluginEnv, page, id string) map[string]string {
	t.Helper()
	m.mu.Lock()
	m.renders = nil
	m.mu.Unlock()
	code, body := fragment(t, e, RoleViewer, page)
	sm := hxGetRe.FindStringSubmatch(body)
	if code != http.StatusOK || sm == nil {
		t.Fatalf("%s: %d %s", page, code, body)
	}
	if code, body := fragment(t, e, RoleViewer, html.UnescapeString(sm[1])); code != http.StatusOK {
		t.Fatalf("slot %s: %d %s", sm[1], code, body)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.renders {
		if r.PluginID == id && r.Request.Slot == manifest.SlotNavPage {
			return r.Request.Context.Params
		}
	}
	t.Fatalf("%s: no nav page render", page)
	return nil
}

func TestNavPageForwardsOneParam(t *testing.T) {
	m := newFakeManager(statusNamed("hb"), statusNamed("other"))
	m.offers = []plugin.SlotOffer{
		offer("hb", manifest.SlotNavPage, "checks", manifest.RoleViewer),
		offer("hb", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
		offer("other", manifest.SlotNavPage, "checks", manifest.RoleViewer),
	}
	e := newPluginEnv(t, m)
	if got := navParams(t, m, e, "/p/hb/checks?check=db1", "hb"); len(got) != 1 || got["check"] != "db1" {
		t.Errorf("one param: %v", got)
	}
	if got := navParams(t, m, e, "/p/hb/checks?check=db2", "hb"); len(got) != 1 || got["check"] != "db2" {
		t.Errorf("second value: %v", got)
	}
	if got := navParams(t, m, e, "/p/hb/checks?check=a%20b%26c", "hb"); got["check"] != "a b&c" {
		t.Errorf("escaped value: %v", got)
	}
	for _, q := range []string{"", "?a=1&b=2", "?check=a&check=b", "?Check=db1", "?check=", "?check=a&", "?&check=a", "?check=db1&a;b=1", "?check=db1&%zz=1", "?check=%E2%80%AEx", "?check=%C2%85", "?check=a%0Ab",
		"?check=" + strings.Repeat("v", 129)} {
		if got := navParams(t, m, e, "/p/hb/checks"+q, "hb"); len(got) != 0 {
			t.Errorf("%q: params %v", q, got)
		}
	}
	if got := navParams(t, m, e, "/p/other/checks?check=db1", "other"); got["check"] != "db1" {
		t.Errorf("other plugin's own page: %v", got)
	}
}

func TestPageParamNeverReachesOtherSlots(t *testing.T) {
	m := newFakeManager(statusNamed("hb"))
	m.offers = []plugin.SlotOffer{
		offer("hb", manifest.SlotNavPage, "checks", manifest.RoleViewer),
		offer("hb", manifest.SlotDashboardPanel, "p", manifest.RoleViewer),
	}
	e := newPluginEnv(t, m)
	fragment(t, e, RoleViewer, "/plugins/slot?slot=dashboard.panel&plugin=hb&slot_id=p&wrap=1&pk=check&pv=db1")
	fragment(t, e, RoleViewer, "/plugins/slot?slot=dashboard.panel&plugin=hb&slot_id=p&wrap=1&check=db1")
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.renders) != 2 {
		t.Fatalf("%d renders", len(m.renders))
	}
	for _, r := range m.renders {
		if len(r.Request.Context.Params) != 0 {
			t.Errorf("panel saw params %v", r.Request.Context.Params)
		}
	}
}

func TestNavPageParamsHaveSeparateSlotURLs(t *testing.T) {
	m := newFakeManager(statusNamed("hb"))
	m.offers = []plugin.SlotOffer{offer("hb", manifest.SlotNavPage, "checks", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	_, a := fragment(t, e, RoleViewer, "/p/hb/checks?check=db1")
	_, b := fragment(t, e, RoleViewer, "/p/hb/checks?check=db2")
	_, c := fragment(t, e, RoleViewer, "/p/hb/checks")
	ua, ub, uc := hxGetRe.FindString(a), hxGetRe.FindString(b), hxGetRe.FindString(c)
	if ua == ub || ua == uc || ub == uc || strings.Contains(uc, "pv=") {
		t.Errorf("slot urls share a render: %s %s %s", ua, ub, uc)
	}
}

func TestNavPageRefreshKeepsParam(t *testing.T) {
	m := newFakeManager(statusNamed("hb"))
	m.offers = []plugin.SlotOffer{offer("hb", manifest.SlotNavPage, "checks", manifest.RoleViewer)}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{statW("V")}}, nil
	}
	e := newPluginEnv(t, m)
	dataSrc := regexp.MustCompile(`data-src="([^"]+)"`)
	_, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=nav.page&plugin=hb&slot_id=checks&pk=check&pv=a%20b%26c")
	sm := dataSrc.FindStringSubmatch(body)
	if sm == nil {
		t.Fatalf("no data-src: %s", body)
	}
	src := html.UnescapeString(sm[1])
	u, err := url.Parse(src)
	if err != nil || u.Query().Get("pk") != "check" || u.Query().Get("pv") != "a b&c" {
		t.Fatalf("data-src %q drops the param", src)
	}
	m.mu.Lock()
	m.renders = nil
	m.mu.Unlock()
	fragment(t, e, RoleViewer, src)
	m.mu.Lock()
	n, got := len(m.renders), ""
	if n == 1 {
		got = m.renders[0].Request.Context.Params["check"]
	}
	m.mu.Unlock()
	if n != 1 || got != "a b&c" {
		t.Fatalf("refresh renders: %d, check %q", n, got)
	}
	_, body = fragment(t, e, RoleViewer, "/plugins/slot?slot=nav.page&plugin=hb&slot_id=checks")
	if sm := dataSrc.FindStringSubmatch(body); sm == nil || strings.Contains(sm[1], "pk=") {
		t.Errorf("no-param data-src: %v", sm)
	}
}
