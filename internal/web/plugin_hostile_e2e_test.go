package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const coreBudget = rowHooksWait + 400*time.Millisecond

// badPlugin answers every plugin call the way a slow, hung, crashing or failing plugin would; hung and slow calls end when the test does.
type badPlugin struct {
	*fakeManager
	mode    string
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
	renders int
}

func newBadPlugin(t *testing.T, fm *fakeManager, mode string) *badPlugin {
	b := &badPlugin{fakeManager: fm, mode: mode, release: make(chan struct{})}
	t.Cleanup(func() { b.once.Do(func() { close(b.release) }) })
	return b
}

func (b *badPlugin) act() error {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	switch b.mode {
	case "slow":
		select {
		case <-b.release:
		case <-time.After(3 * time.Second):
		}
	case "hung":
		<-b.release
	case "crash":
		panic("plugin crashed")
	}
	return errors.New("plugin unavailable")
}

func (b *badPlugin) RowHooks(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	return plugin.RowHooksResult{}, b.act()
}

func (b *badPlugin) StatTiles(string, manifest.Role) ([]plugin.StatTile, error) {
	return nil, b.act()
}

func (b *badPlugin) RenderSlot(plugin.UIRequest) (protocol.RenderResult, error) {
	b.mu.Lock()
	b.renders++
	b.mu.Unlock()
	return protocol.RenderResult{}, b.act()
}

func (b *badPlugin) ActionRefusal(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
	return plugin.ActionRefusalResult{}, b.act()
}

type corePage struct {
	name, path string
	marks      []string
	env        func(t *testing.T, m plugin.Manager, fm *fakeManager) *pluginEnv
}

func corePages() []corePage {
	return []corePage{
		{"monitoring", "/monitoring", []string{`data-name="web"`, `data-name="db"`}, monitoringHookEnv},
		{"fleet", "/fleet", []string{`data-node-id="web1"`}, func(t *testing.T, m plugin.Manager, fm *fakeManager) *pluginEnv {
			return fleetHookEnv(t, fm)
		}},
		{"errors", "/n/web1/errors", []string{"disk full"}, func(t *testing.T, m plugin.Manager, fm *fakeManager) *pluginEnv {
			return errorsHookEnv(t, fm)
		}},
		{"alerts", "/alerts", []string{"Disk full"}, func(t *testing.T, m plugin.Manager, fm *fakeManager) *pluginEnv {
			return alertHookEnv(t, fm)
		}},
	}
}

func TestBadPluginNeverHoldsACorePage(t *testing.T) {
	for _, mode := range []string{"slow", "hung", "crash", "error"} {
		for _, pg := range corePages() {
			t.Run(pg.name+"/"+mode, func(t *testing.T) {
				fm := newFakeManager(hookStatus("bad", "Bad", "stop"))
				bad := newBadPlugin(t, fm, mode)
				env := pg.env(t, bad, fm)
				env.d.Plugins = func() plugin.Manager { return bad }
				env.h = newHandler(env.d)
				start := time.Now()
				rr := env.get(RoleAdmin, pg.path)
				if el := time.Since(start); el > coreBudget {
					t.Errorf("page took %v", el)
				}
				if rr.Code != http.StatusOK {
					t.Fatalf("status %d", rr.Code)
				}
				for _, mark := range pg.marks {
					if !strings.Contains(rr.Body.String(), mark) {
						t.Errorf("core data %q missing", mark)
					}
				}
				bad.mu.Lock()
				defer bad.mu.Unlock()
				if bad.calls == 0 {
					t.Errorf("the plugin was never asked, so the test proves nothing")
				}
			})
		}
	}
}

func TestBadPluginNeverHoldsTheDashboard(t *testing.T) {
	for _, mode := range []string{"slow", "hung", "crash", "error"} {
		t.Run(mode, func(t *testing.T) {
			fm := newFakeManager()
			fm.offers = []plugin.SlotOffer{offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer), offer("p", manifest.SlotDashboardPanel, "panel", manifest.RoleViewer)}
			bad := newBadPlugin(t, fm, mode)
			d := dashboardTestDeps(t)
			d.Plugins = func() plugin.Manager { return bad }
			e := &pluginEnv{t: t, d: d, h: newHandler(d), m: fm, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
			optInStat(e, "stat:p/s", "p/panel")
			start := time.Now()
			rr := e.get(RoleViewer, "/")
			if el := time.Since(start); el > coreBudget {
				t.Errorf("dashboard took %v", el)
			}
			body := rr.Body.String()
			if rr.Code != http.StatusOK || len(statRow(body)) != 4 || !strings.Contains(body, "37") {
				t.Fatalf("code %d, %d tiles", rr.Code, len(statRow(body)))
			}
			bad.mu.Lock()
			defer bad.mu.Unlock()
			if bad.calls == 0 {
				t.Errorf("the plugin was never asked")
			}
			if bad.renders != 0 {
				t.Errorf("the page itself rendered a panel: %d", bad.renders)
			}
		})
	}
}

func TestActionsRunOnlyByCSRFPost(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus(), digestStatus())
	a := e.as(RoleAdmin)
	for _, target := range []string{"/plugins/action", "/plugins/confirm?plugin=digest&action=send-now&confirmed=1", stopURL + "&confirmed=1&nonce=x"} {
		a.hx(http.MethodGet, target, nil)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(a.c)
		rr := httptest.NewRecorder()
		e.h.ServeHTTP(rr, req)
	}
	form := map[string][]string{"plugin": {"digest"}, "action": {"send-now"}, "confirmed": {"1"}}
	noCSRF := httptest.NewRequest(http.MethodPost, "/plugins/action", strings.NewReader(url.Values(form).Encode()))
	noCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noCSRF.AddCookie(a.c)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, noCSRF)
	if rr.Code != http.StatusForbidden {
		t.Errorf("POST without a CSRF token: %d", rr.Code)
	}
	badCSRF := map[string][]string{"plugin": {"digest"}, "action": {"send-now"}, "confirmed": {"1"}, "csrf_token": {"forged"}}
	if rr := e.postRaw(a.c, "/plugins/action", badCSRF); rr.Code != http.StatusForbidden {
		t.Errorf("POST with a forged CSRF token: %d", rr.Code)
	}
	m.mu.Lock()
	n := len(m.actions)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d actions ran without a POST and a CSRF token", n)
	}
	if rr := a.post("/plugins/action", form); rr.Code >= 400 {
		t.Fatalf("the real POST failed: %d %s", rr.Code, rr.Body.String())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.actions) != 1 {
		t.Fatalf("the real POST ran %d actions", len(m.actions))
	}
}

func TestConfirmProvenanceCannotBeForged(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus(), digestStatus())
	a := e.as(RoleAdmin)
	const forged = "FORGED-BY-QUERY"
	cases := map[string]string{
		"unknown plugin": "/plugins/confirm?plugin=ghost&action=stop&label=" + forged + "&confirm=" + forged + "&name=" + forged,
		"unknown action": "/plugins/confirm?plugin=containers&action=nuke&label=" + forged + "&confirm=" + forged,
		"unknown node":   "/plugins/confirm?plugin=containers&action=stop&target=ua-x&node=" + forged,
		"query text":     stopURL + "&label=" + forged + "&confirm=" + forged + "&verb=" + forged + "&plugin_name=" + forged,
	}
	for name, target := range cases {
		rr := a.hx(http.MethodGet, target, nil)
		body := rr.Body.String()
		if strings.Contains(body, forged) {
			t.Errorf("%s: query text reached the dialog", name)
		}
		if name != "query text" && (strings.Contains(body, `class="pw-host-mark`) || strings.Contains(body, `name="nonce"`) || strings.Contains(body, `name="confirmed"`)) {
			t.Errorf("%s: got a runnable dialog (%d)", name, rr.Code)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.actions) != 0 {
		t.Fatalf("%d actions ran", len(m.actions))
	}
}

const (
	evilMarkup = `"><script>alert(1)</script>`
	evilBidi   = "ev‮il"
)

var hostClassRE = regexp.MustCompile(`class="[^"]*\bpw-(host-mark|run)\b`)

func hostileStatus(evil string) plugin.Status {
	st := hookStatus("hostile", evil, "restart")
	st.Manifest.Contributes.Actions[0].Label = evil
	st.Manifest.Contributes.Actions[0].Confirm = evil
	st.Manifest.Contributes.Slots = []manifest.SlotDecl{
		{Slot: manifest.SlotNavPage, ID: "main", Title: evil, MinRole: manifest.RoleViewer},
		{Slot: manifest.SlotDashboardPanel, ID: "panel", Title: evil, MinRole: manifest.RoleViewer},
		{Slot: manifest.SlotContainerAction, ID: "restart", Title: evil, MinRole: manifest.RoleAdmin},
	}
	return st
}

func hostileManager(evil string) *fakeManager {
	m := newFakeManager(hostileStatus(evil))
	m.offers = []plugin.SlotOffer{
		{PluginID: "hostile", PluginName: evil, Slot: manifest.SlotNavPage, SlotID: "main", Title: evil, MinRole: manifest.RoleViewer},
		{PluginID: "hostile", PluginName: evil, Slot: manifest.SlotDashboardPanel, SlotID: "panel", Title: evil, MinRole: manifest.RoleViewer},
		{PluginID: "hostile", PluginName: evil, Slot: manifest.SlotContainerAction, SlotID: "restart", Title: evil, MinRole: manifest.RoleAdmin},
	}
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		res := plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{}}
		col := plugin.RowColumn{PluginID: "hostile", PluginName: evil, SlotID: "c", Title: evil, Cells: map[string]protocol.Cell{}}
		for _, row := range r.Rows {
			res.Actions[row.Key] = []plugin.RowAction{hookAction("hostile", evil, "restart", evil)}
			col.Cells[row.Key] = protocol.Cell{Text: evil}
		}
		res.Columns = []plugin.RowColumn{col}
		return res, nil
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		return []plugin.StatTile{statTile("hostile", "s", evil, protocol.StatWidget{Value: "1", Unit: evil, Hint: evil})}, nil
	}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetText, Title: evil, Text: &protocol.TextWidget{Text: evil}},
			typedW(cols(evil), []protocol.Cell{txt(evil)}),
			{Kind: protocol.WidgetKV, Title: "kv", KV: &protocol.KVWidget{Items: []protocol.KV{{Key: evil, Value: "v"}}}},
			{Kind: protocol.WidgetStatus, Title: "st", Status: &protocol.StatusWidget{Items: []protocol.StatusItem{{Name: evil, State: "up"}}}},
			{Kind: protocol.WidgetForm, Title: "f", Form: &protocol.FormWidget{Action: "restart", Submit: evil, Fields: []protocol.FormField{{Name: "n", Label: evil, Type: "string"}}}},
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart"}},
		}}, nil
	}
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: evil}, nil
	}
	return m
}

func TestHostilePluginEveryString(t *testing.T) {
	for name, evil := range map[string]string{"markup": evilMarkup, "bidi": evilBidi} {
		t.Run(name, func(t *testing.T) {
			check := func(surface string, rr *httptest.ResponseRecorder, dialog bool) {
				t.Helper()
				body := rr.Body.String()
				if rr.Code >= 500 {
					t.Errorf("%s: status %d", surface, rr.Code)
				}
				if strings.Contains(body, "<script>alert") || strings.Contains(body, `"><script`) {
					t.Errorf("%s: plugin markup reached the page", surface)
				}
				for _, r := range []rune{'‮', '\u0085'} {
					if strings.ContainsRune(body, r) {
						t.Errorf("%s: control %U reached the page", surface, r)
					}
				}
				if name == "markup" && !strings.Contains(body, "&lt;script&gt;") && !strings.Contains(body, "&lt;script") {
					t.Errorf("%s: the plugin's text was not rendered, so the check proves nothing", surface)
				}
				if !dialog && hostClassRE.MatchString(body) {
					t.Errorf("%s: host class outside the dialog", surface)
				}
			}
			fm := hostileManager(evil)
			me := monitoringHookEnv(t, fm, fm)
			check("monitoring", me.get(RoleAdmin, "/monitoring"), false)
			check("drawer", me.get(RoleAdmin, "/plugins/slot?slot=container.action&container=web&state=running"), false)
			check("nav fragment", me.get(RoleAdmin, "/plugins/slot?slot=nav.page&plugin=hostile&slot_id=main"), false)
			check("nav page", me.get(RoleAdmin, "/p/hostile/main"), false)
			check("confirm", me.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?plugin=hostile&action=restart&container=web", nil), true)
			check("confirm page", me.get(RoleAdmin, "/plugins/confirm?plugin=hostile&action=restart&container=web"), true)
			check("result", me.as(RoleAdmin).hx(http.MethodPost, "/plugins/action", map[string][]string{"plugin": {"hostile"}, "action": {"restart"}, "container": {"web"}, "confirmed": {"1"}}), true)
			check("fleet", fleetHookEnv(t, fm).get(RoleAdmin, "/fleet"), false)
			check("errors", errorsHookEnv(t, fm).get(RoleAdmin, "/n/web1/errors"), false)
			ae := alertHookEnv(t, fm)
			check("alerts", ae.get(RoleAdmin, "/alerts"), false)
			check("alert detail", ae.get(RoleAdmin, "/alerts/detail?key="+url.QueryEscape(alertHookKey)), false)
			de := &pluginEnv{t: t, d: dashboardTestDeps(t), m: fm}
			de.d.Plugins = func() plugin.Manager { return fm }
			de.h, de.users, de.sessions = newHandler(de.d), newUserStore(de.d.StateDir), newSessionStore(de.d.StateDir)
			optInStat(de, "stat:hostile/s", "hostile/panel")
			check("dashboard", de.get(RoleViewer, "/"), false)
			panel := de.get(RoleViewer, "/plugins/slot?slot=dashboard.panel&plugin=hostile&slot_id=panel")
			check("dashboard panel", panel, false)
			if name == "bidi" && !strings.Contains(panel.Body.String(), "was refused") {
				t.Errorf("bidi widgets were not shown as refused")
			}
		})
	}
}

func TestParamsReachOnlyNavPageAndAlertSection(t *testing.T) {
	st := statusNamed("demo")
	st.Granted = append(st.Granted, manifest.PermAlertsRead)
	m := newFakeManager(st)
	slots := []manifest.Slot{manifest.SlotNavPage, manifest.SlotAlertSection, manifest.SlotContainerSection, manifest.SlotHostSection, manifest.SlotDashboardPanel, manifest.SlotAlertColumn}
	for _, s := range slots {
		m.offers = append(m.offers, offer("demo", s, "s", manifest.RoleViewer))
	}
	e := newPluginEnv(t, m)
	for _, s := range slots {
		m.mu.Lock()
		m.renders = nil
		m.mu.Unlock()
		e.get(RoleViewer, "/plugins/slot?slot="+string(s)+"&plugin=demo&slot_id=s&container=web&alert=k1&pk=check&pv=db1&check=db1&param.check=db1")
		m.mu.Lock()
		if len(m.renders) != 1 {
			t.Errorf("%s: %d renders", s, len(m.renders))
		}
		for _, r := range m.renders {
			got := r.Request.Context.Params
			var want map[string]string
			switch s {
			case manifest.SlotNavPage:
				want = map[string]string{"check": "db1"}
			case manifest.SlotAlertSection:
				want = map[string]string{"alert": "k1"}
			}
			if err := protocol.CheckSlotParams(s, got); err != nil || len(got) != len(want) || got["check"] != want["check"] || got["alert"] != want["alert"] {
				t.Errorf("%s: params %v (%v), want %v", s, got, err, want)
			}
		}
		m.mu.Unlock()
	}
}

func TestWidgetCapHoldsEndToEnd(t *testing.T) {
	var ws []protocol.Widget
	m := newFakeManager(demoStatus())
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotNavPage, "main", manifest.RoleViewer)}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) { return protocol.RenderResult{Widgets: ws}, nil }
	e := newPluginEnv(t, m)
	for i := 0; i < protocol.MaxWidgetsPerSlot; i++ {
		ws = append(ws, statW("1"))
	}
	if code, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main"); code != 200 || strings.Count(body, "plugin-widget") != protocol.MaxWidgetsPerSlot || strings.Contains(body, "plugin-error") {
		t.Fatalf("at the cap: %d", code)
	}
	ws = append(ws, statW("1"))
	code, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main")
	if code != 200 || strings.Contains(body, "plugin-widget") || !strings.Contains(body, "plugin-error") {
		t.Fatalf("over the cap: %d\n%s", code, body)
	}
	rows := make([][]protocol.Cell, protocol.MaxTableRows+1)
	for i := range rows {
		rows[i] = []protocol.Cell{txt("r")}
	}
	ws = []protocol.Widget{typedW(cols("a"), rows...)}
	if code, body := fragment(t, e, RoleViewer, "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main"); code != 200 || strings.Contains(body, "<table") || !strings.Contains(body, "plugin-error") {
		t.Fatalf("501 rows: %d", code)
	}
}

func TestOldChildNodeRendersWithoutHooks(t *testing.T) {
	fm := newFakeManager(hookStatus("containers", "Container control", "stop"))
	fm.offers = []plugin.SlotOffer{offer("containers", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
	fm.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{}, protocol.ErrUnavailable
	}
	fm.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) { return nil, protocol.ErrUnavailable }
	e := monitoringHookEnv(t, fm, fm)
	rr := e.get(RoleAdmin, "/monitoring")
	body := rr.Body.String()
	if rr.Code != http.StatusOK || !strings.Contains(body, `data-name="web"`) || strings.Contains(tableOf(body, "tbl-containers"), "card-actions") {
		t.Fatalf("monitoring: %d", rr.Code)
	}
	d := dashboardTestDeps(t)
	d.Plugins = func() plugin.Manager { return fm }
	de := &pluginEnv{t: t, d: d, h: newHandler(d), m: fm, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
	optInStat(de, "stat:containers/s")
	rr = de.get(RoleViewer, "/")
	if rr.Code != http.StatusOK || len(statRow(rr.Body.String())) != 4 {
		t.Fatalf("dashboard: %d, %d tiles", rr.Code, len(statRow(rr.Body.String())))
	}
}
