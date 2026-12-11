package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func issuesStatus() plugin.Status {
	st := hookStatus("issues", "Issues", "draft")
	st.Manifest.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotErrorAction, ID: "draft", MinRole: manifest.RoleAdmin}}
	return st
}

func errorHookAPI() *fakeErrorsAPI {
	now := time.Now().UTC()
	g := core.ErrorGroup{ErrID: "cccccccccccc", Component: "collector", Level: "ERROR", Msg: "disk full", Hosts: []string{"web1", "web2"}, Count: 4, First: now.Add(-time.Hour), Last: now.Add(-time.Minute)}
	latest := core.ErrorRecord{Time: now.Format(time.RFC3339Nano), Level: "ERROR", Component: "collector", ErrID: "cccccccccccc", Msg: "disk full", Host: "web1", Count: 4}
	return &fakeErrorsAPI{groups: []core.ErrorGroup{g}, details: map[string]core.ErrorDetail{"cccccccccccc": {Group: g, Latest: latest, Recent: []core.ErrorRecord{latest}}}}
}

func errorsHookEnv(t *testing.T, m *fakeManager) *pluginEnv {
	t.Helper()
	d := fleetMasterDeps(t, fleetFiveNodeRoster())
	api := errorHookAPI()
	d.Errors = func() core.ErrorsAPI { return api }
	d.Plugins = func() plugin.Manager { return m }
	return &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
}

func errorHooks(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	if r.Object != "error" {
		return plugin.RowHooksResult{}, nil
	}
	return plugin.RowHooksResult{
		Actions: map[string][]plugin.RowAction{"cccccccccccc": {hookAction("issues", "Issues", "draft", "Draft")}},
		Columns: []plugin.RowColumn{{PluginID: "issues", PluginName: "Issues", SlotID: "ticket", Title: "Ticket", Cells: map[string]protocol.Cell{"cccccccccccc": {Text: "T-9"}}}},
	}, nil
}

func TestErrorsHooksUseLocalPlugins(t *testing.T) {
	m := newFakeManager(issuesStatus())
	m.hooksFn = errorHooks
	e := errorsHookEnv(t, m)
	rr := e.get(RoleAdmin, "/n/web1/errors")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	var req plugin.RowHooksRequest
	for _, r := range m.hooksReqs {
		if r.Object == "error" {
			req = r
		}
	}
	if req.Node != "" || req.Object != "error" || len(req.Rows) != 1 {
		t.Fatalf("request = %+v", req)
	}
	if req.Rows[0].Key != "cccccccccccc" || req.Rows[0].Origin != "web1,web2" {
		t.Errorf("row = %+v", req.Rows[0])
	}
	if !strings.Contains(rr.Body.String(), `<span class="nowrap">web1</span>, <span class="nowrap">web2</span>`) {
		t.Errorf("the Host cell changed")
	}
}

func TestErrorActionCarriesOrigin(t *testing.T) {
	m := newFakeManager(issuesStatus())
	m.hooksFn = errorHooks
	m.actionFn = func(r protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: "drafted", Widgets: []protocol.Widget{linkW("", protocol.Link{Label: "File it", URL: "https://github.com/acme/app/issues/new?title=x"})}}, nil
	}
	e := errorsHookEnv(t, m)
	body := e.get(RoleAdmin, "/errors").Body.String()
	href := regexp.MustCompile(`href="(/plugins/confirm\?[^"]+)"`).FindStringSubmatch(body)
	if href == nil {
		t.Fatalf("no Draft link:\n%s", body)
	}
	u, _ := url.Parse(html.UnescapeString(href[1]))
	q := u.Query()
	if q.Get("plugin") != "issues" || q.Get("action") != "draft" || q.Get("target") != "cccccccccccc" || q.Get("param.origin") != "web1,web2" || !strings.Contains(href[1], "param.origin=web1%2Cweb2") {
		t.Fatalf("link = %v (%s)", q, href[1])
	}
	dlg := e.get(RoleAdmin, u.RequestURI())
	if dlg.Code != http.StatusOK || !strings.Contains(dlg.Body.String(), `name="param.origin" value="web1,web2"`) {
		t.Fatalf("dialog: %d\n%s", dlg.Code, dlg.Body.String())
	}
	rr := e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"issues"}, "action": {"draft"}, "confirmed": {"1"}, "param.target": {"cccccccccccc"}, "param.origin": {"web1,web2"}})
	if rr.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("action: %d %d", rr.Code, len(m.actions))
	}
	got := m.actions[0]
	if got.Request.Params["target"] != "cccccccccccc" || got.Request.Params["origin"] != "web1,web2" || got.Request.Context.Node != "" || got.Node != "" {
		t.Errorf("invoke = %+v", got)
	}
	if b := rr.Body.String(); !strings.Contains(b, "File it") || !strings.Contains(b, "github.com") {
		t.Errorf("result lacks the link and its host:\n%s", b)
	}
}

func TestOriginOnlyForErrorActions(t *testing.T) {
	st := issuesStatus()
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions, manifest.ActionDecl{ID: "other", Label: "Other", MinRole: manifest.RoleAdmin, Mutating: true})
	m := newFakeManager(st)
	e := errorsHookEnv(t, m)
	e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"issues"}, "action": {"other"}, "confirmed": {"1"}, "param.target": {"x"}, "param.origin": {"web1"}})
	e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"issues"}, "action": {"draft"}, "confirmed": {"1"}, "param.target": {"x"}, "param.origin": {strings.Repeat("a", protocol.MaxWidgetString+1)}})
	if len(m.actions) != 2 {
		t.Fatalf("%d actions", len(m.actions))
	}
	if _, ok := m.actions[0].Request.Params["origin"]; ok {
		t.Errorf("origin reached an action that is not an error action")
	}
	if _, ok := m.actions[1].Request.Params["origin"]; ok {
		t.Errorf("an oversized origin was accepted")
	}
}

func TestErrorDetailHasActions(t *testing.T) {
	m := newFakeManager(issuesStatus())
	m.hooksFn = errorHooks
	e := errorsHookEnv(t, m)
	body := e.get(RoleAdmin, "/errors/cccccccccccc").Body.String()
	i := strings.Index(body, `class="err-actions"`)
	if i < 0 || !strings.Contains(body[i:], ">Actions<") || !strings.Contains(body[i:], "action=draft") || !strings.Contains(body[i:], "param.origin=web1%2Cweb2") {
		t.Fatalf("detail has no Actions row:\n%s", body)
	}
	var seen bool
	for _, r := range m.hooksReqs {
		seen = seen || r.Object == "error" && r.Node == "" && len(r.Rows) == 1 && r.Rows[0].Key == "cccccccccccc" && r.Rows[0].Origin == "web1,web2"
	}
	if !seen {
		t.Errorf("detail did not ask for error hooks: %+v", m.hooksReqs)
	}
	m.hooksFn = nil
	if b := e.get(RoleAdmin, "/errors/cccccccccccc").Body.String(); strings.Contains(b, "err-actions") {
		t.Errorf("an Actions row without actions")
	}
}

func TestErrorColumn(t *testing.T) {
	m := newFakeManager(issuesStatus())
	m.hooksFn = errorHooks
	e := errorsHookEnv(t, m)
	body := e.get(RoleAdmin, "/errors").Body.String()
	tbl := body[strings.Index(body, `class="cards err-groups"`):]
	tbl = tbl[:strings.Index(tbl, "</table>")]
	head := tbl[:strings.Index(tbl, "</thead>")]
	iCol, iMsg, iAct := strings.Index(head, ">Ticket"), strings.Index(head, ">Message<"), strings.Index(head, "rh-actions")
	if iCol < 0 || !(iCol < iMsg && iMsg < iAct) {
		t.Errorf("header order (col %d, message %d, actions %d):\n%s", iCol, iMsg, iAct, head)
	}
	if !regexp.MustCompile(`data-label="Ticket"[^>]*>.*T-9`).MatchString(tbl) {
		t.Errorf("cell missing:\n%s", tbl)
	}
	if !strings.Contains(tbl, `colspan="8"`) && strings.Contains(tbl, "No errors recorded") {
		t.Errorf("empty-state colspan")
	}
	for _, r := range m.hooksReqs {
		if r.Object == "error" && r.Role != manifest.RoleAdmin {
			t.Errorf("role = %q", r.Role)
		}
	}
}

func TestErrorsPageSurvivesHookFailure(t *testing.T) {
	m := newFakeManager(issuesStatus())
	e := errorsHookEnv(t, m)
	e.d.Plugins = func() plugin.Manager { return &slowHooks{fakeManager: m, d: 3 * time.Second} }
	e.h = newHandler(e.d)
	start := time.Now()
	rr := e.get(RoleAdmin, "/errors")
	if rr.Code != http.StatusOK || time.Since(start) > 900*time.Millisecond || !strings.Contains(rr.Body.String(), "disk full") {
		t.Errorf("errors page waited or failed: %d %v", rr.Code, time.Since(start))
	}
}
