package web

import (
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const alertHookKey = "disk:/ data"

func noiseStatus() plugin.Status {
	st := hookStatus("noise", "Noise", "note")
	st.Manifest.Permissions = append(st.Manifest.Permissions, manifest.PermAlertsRead)
	st.Granted = append(st.Granted, manifest.PermAlertsRead)
	st.Manifest.Contributes.Slots = []manifest.SlotDecl{
		{Slot: manifest.SlotAlertColumn, ID: "noise", Title: "Noise"},
		{Slot: manifest.SlotAlertAction, ID: "note", MinRole: manifest.RoleAdmin, States: []string{"firing"}},
	}
	return st
}

func alertHookEnv(t *testing.T, m *fakeManager, active ...protocol.AlertRecord) *pluginEnv {
	t.Helper()
	d, _, _ := configTestDeps(t)
	if active == nil {
		active = []protocol.AlertRecord{{Key: alertHookKey, Title: "Disk full", Severity: "critical", Time: time.Now().Add(-5 * time.Minute).Unix(), Source: "disk:/ data = 95 >= 90"}}
	}
	d.API = fakeAPI{active: active, history: []protocol.AlertRecord{
		{Key: alertHookKey, Title: "Disk full", Severity: "critical", Kind: "fire", Source: "disk", Time: time.Now().Add(-5 * time.Minute).Unix(), DeliveredTo: []string{"Telegram"}},
		{Key: "old:alert", Title: "Old alert", Severity: "warning", Kind: "recover", Source: "x", Time: time.Now().Add(-time.Hour).Unix()},
	}}
	d.Plugins = func() plugin.Manager { return m }
	return &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
}

func alertHooks(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	if r.Object != "alert" {
		return plugin.RowHooksResult{}, nil
	}
	return plugin.RowHooksResult{
		Actions: map[string][]plugin.RowAction{alertHookKey: {hookAction("noise", "Noise", "note", "Note")}},
		Columns: []plugin.RowColumn{{PluginID: "noise", PluginName: "Noise", SlotID: "noise", Title: "Noise", Cells: map[string]protocol.Cell{alertHookKey: {Text: "flapping"}}}},
	}, nil
}

func firingTable(body string) string {
	tbl := tableOf(body, "alerts-firing")
	return tbl
}

func TestAlertHooks(t *testing.T) {
	m := newFakeManager(noiseStatus())
	m.hooksFn = alertHooks
	e := alertHookEnv(t, m)
	body := e.get(RoleAdmin, "/alerts").Body.String()
	tbl := firingTable(body)
	if tbl == "" {
		t.Fatalf("no firing table:\n%s", body)
	}
	head := tbl[:strings.Index(tbl, "</thead>")]
	iSince, iNoise := strings.Index(head, ">Since<"), strings.Index(head, ">Noise")
	if iSince < 0 || iNoise < iSince {
		t.Errorf("Noise must follow every core data column:\n%s", head)
	}
	row := tbl[strings.Index(tbl, "<tbody"):]
	if !regexp.MustCompile(`data-label="Noise"[^>]*>.*flapping`).MatchString(row) {
		t.Errorf("noise cell missing:\n%s", row)
	}
	if n := strings.Count(row, `class="card-actions`); n != 1 {
		t.Fatalf("%d actions cells:\n%s", n, row)
	}
	cell := row[strings.Index(row, `class="card-actions`):]
	if iAck, iNote := strings.Index(cell, ">Ack<"), strings.Index(cell, "action=note"); iAck < 0 || iNote < iAck {
		t.Errorf("plugin action must sit next to Ack:\n%s", cell)
	}
	href := regexp.MustCompile(`href="(/plugins/confirm\?[^"]+)"`).FindStringSubmatch(cell)
	u, _ := url.Parse(html.UnescapeString(href[1]))
	if q := u.Query(); q.Get("plugin") != "noise" || q.Get("target") != alertHookKey || q.Get("node") != "" {
		t.Errorf("link = %v", q)
	}
	var req plugin.RowHooksRequest
	for _, r := range m.hooksReqs {
		if r.Object == "alert" {
			req = r
		}
	}
	if len(req.Rows) != 1 || req.Rows[0].Key != alertHookKey || req.Rows[0].State != "firing" {
		t.Errorf("request = %+v", req)
	}
	hist := body[strings.Index(body, "Recent history"):]
	if strings.Contains(hist, ">Noise") || strings.Contains(hist, "card-actions") {
		t.Errorf("history table carries plugin hooks")
	}

	e2 := alertHookEnv(t, m, protocol.AlertRecord{Key: alertHookKey, Title: "Disk full", Time: 1, Acked: true, Source: "s"})
	e2.get(RoleAdmin, "/alerts")
	var states []string
	for _, r := range m.hooksReqs {
		for _, row := range r.Rows {
			states = append(states, row.State)
		}
	}
	if !strings.Contains(strings.Join(states, ","), "acked") {
		t.Errorf("states = %v", states)
	}
}

func TestAlertDetailHasPluginActions(t *testing.T) {
	m := newFakeManager(noiseStatus())
	m.hooksFn = alertHooks
	e := alertHookEnv(t, m)
	body := e.get(RoleAdmin, "/alerts/detail?key="+url.QueryEscape(alertHookKey)).Body.String()
	i := strings.Index(body, `class="err-actions"`)
	if i < 0 || !strings.Contains(body[i:], ">Actions<") || !strings.Contains(body[i:], "action=note") || !strings.Contains(body[i:], ">Ack<") {
		t.Fatalf("detail has no Actions row:\n%s", body)
	}
	m.hooksFn = nil
	if b := e.get(RoleAdmin, "/alerts/detail?key="+url.QueryEscape(alertHookKey)).Body.String(); strings.Contains(b, "action=note") {
		t.Errorf("a plugin action without hooks")
	}
}

func TestAlertsPageSurvivesHookFailure(t *testing.T) {
	m := newFakeManager(noiseStatus())
	e := alertHookEnv(t, m)
	e.d.Plugins = func() plugin.Manager { return &slowHooks{fakeManager: m, d: 3 * time.Second} }
	e.h = newHandler(e.d)
	start := time.Now()
	rr := e.get(RoleAdmin, "/alerts")
	if rr.Code != http.StatusOK || time.Since(start) > 900*time.Millisecond || !strings.Contains(rr.Body.String(), "Disk full") {
		t.Errorf("alerts waited or failed: %d %v", rr.Code, time.Since(start))
	}
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{}, errors.New("boom")
	}
	e.d.Plugins = func() plugin.Manager { return m }
	e.h = newHandler(e.d)
	rr = e.get(RoleAdmin, "/alerts")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Disk full") || !strings.Contains(rr.Body.String(), ">Ack<") {
		t.Errorf("core alert rows lost on a plugin failure: %d", rr.Code)
	}
}

func TestAlertColumnsRereadAfterColdCache(t *testing.T) {
	m := newFakeManager(noiseStatus())
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		res, _ := alertHooks(r)
		res.Columns[0].Cells = nil
		return res, nil
	}
	e := alertHookEnv(t, m)
	body := e.get(RoleAdmin, "/alerts").Body.String()
	tag := regexp.MustCompile(`<table[^>]*alerts-firing[^>]*>`).FindString(body)
	if !strings.Contains(tag, "data-rowcells-load") || !strings.Contains(tag, `data-rowcells="/plugins/rowcells?object=alert"`) {
		t.Fatalf("a cold alerts table does not ask for a re-read: %s", tag)
	}
	m.hooksFn = alertHooks
	rr := e.get(RoleViewer, "/plugins/rowcells?object=alert")
	b := rr.Body.String()
	if rr.Code != http.StatusOK || !strings.Contains(b, `hx-swap-oob="outerHTML"`) || !strings.Contains(b, "flapping") || strings.Contains(b, "<html") {
		t.Fatalf("rowcells for alerts: %d\n%s", rr.Code, b)
	}
	body = e.get(RoleAdmin, "/alerts").Body.String()
	if !strings.Contains(body, `data-rowcells="/plugins/rowcells?object=alert"`) || strings.Contains(body, "data-rowcells-load") {
		t.Errorf("a warm alerts table must still reload after an action")
	}
}

func TestAlertDialogNamesTheAlert(t *testing.T) {
	m := newFakeManager(noiseStatus())
	e := alertHookEnv(t, m)
	q := "/plugins/confirm?plugin=noise&action=note&target=" + url.QueryEscape(alertHookKey)
	b := e.get(RoleAdmin, q).Body.String()
	if !strings.Contains(b, "<b>Note</b> on <b>alert Disk full</b>") {
		t.Errorf("dialog does not name the alert:\n%s", b)
	}
	rr := e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"noise"}, "action": {"note"}, "confirmed": {"1"}, "param.target": {alertHookKey}})
	if !strings.Contains(rr.Body.String(), "<b>Note</b> on <b>alert Disk full</b>") {
		t.Errorf("outcome does not name the alert:\n%s", rr.Body.String())
	}
	b = e.get(RoleAdmin, "/plugins/confirm?plugin=noise&action=note&target=nokey").Body.String()
	if !strings.Contains(b, "<b>Note</b> on <b>alert nokey</b>") {
		t.Errorf("an unknown alert falls back to its key:\n%s", b)
	}
}

func TestAlertSections(t *testing.T) {
	a, b := noiseStatus(), hookStatus("correlate", "What changed")
	a.Manifest.Contributes.Slots = append(a.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotAlertSection, ID: "noise", Title: "Noise"})
	a.GrantedPlacements = []string{"section alert noise"}
	b.Manifest.Permissions = append(b.Manifest.Permissions, manifest.PermAlertsRead)
	b.Granted = append(b.Granted, manifest.PermAlertsRead)
	b.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotAlertSection, ID: "changes", Title: "What changed"}}
	b.GrantedPlacements = []string{"section alert changes"}
	c := hookStatus("nogrant", "No grant")
	c.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotAlertSection, ID: "x", Title: "X"}}
	c.GrantedPlacements = []string{"section alert x"}
	d := noiseStatus()
	d.ID, d.Manifest.ID = "unplaced", "unplaced"
	d.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotAlertSection, ID: "y", Title: "Y"}}
	m := newFakeManager(a, b, c, d)
	offer := func(pid, name, id, title string) plugin.SlotOffer {
		return plugin.SlotOffer{PluginID: pid, PluginName: name, Slot: manifest.SlotAlertSection, SlotID: id, Title: title, MinRole: manifest.RoleViewer}
	}
	m.offers = []plugin.SlotOffer{offer("noise", "Noise", "noise", "Noise"), offer("correlate", "What changed", "changes", "What changed"), offer("nogrant", "No grant", "x", "X"), offer("unplaced", "Unplaced", "y", "Y")}
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "fires " + r.Request.Context.Params["alert"]}}}}, nil
	}
	e := alertHookEnv(t, m)
	body := e.get(RoleViewer, "/alerts/detail?key="+url.QueryEscape(alertHookKey)).Body.String()
	hrefs := regexp.MustCompile(`hx-get="([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(hrefs) != 2 {
		t.Fatalf("%d section placeholders, want 2:\n%s", len(hrefs), body)
	}
	for i, id := range []string{"noise", "changes"} {
		u, _ := url.Parse(html.UnescapeString(hrefs[i][1]))
		q := u.Query()
		if q.Get("slot") != "alert.section" || q.Get("slot_id") != id || q.Get("alert") != alertHookKey || q.Get("wrap") != "1" || q.Get("plugin") == "" {
			t.Errorf("placeholder %d = %v", i, q)
		}
	}
	u, _ := url.Parse(html.UnescapeString(hrefs[0][1]))
	rr := e.get(RoleViewer, u.RequestURI())
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "fires "+alertHookKey) || !strings.Contains(rr.Body.String(), "Noise") {
		t.Fatalf("slot: %d\n%s", rr.Code, rr.Body.String())
	}
	if len(m.renders) != 1 || m.renders[0].Request.Context.Params["alert"] != alertHookKey {
		t.Errorf("renders = %+v", m.renders)
	}
	m.renderFn = nil
	if rr := e.get(RoleViewer, u.RequestURI()); rr.Body.Len() != 0 {
		t.Errorf("zero widgets must give an empty body: %q", rr.Body.String())
	}
	if rr := e.get(RoleViewer, "/plugins/slot?slot=alert.section&plugin=noise&slot_id=noise&wrap=1"); rr.Code != http.StatusBadRequest {
		t.Errorf("a section without an alert = %d", rr.Code)
	}
	if rr := e.get(RoleViewer, "/plugins/slot?slot=alert.section&plugin=unplaced&slot_id=y&wrap=1&alert=k"); rr.Code != http.StatusNotFound {
		t.Errorf("an ungranted section rendered: %d", rr.Code)
	}
}
