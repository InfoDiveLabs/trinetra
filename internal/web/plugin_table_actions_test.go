package web

import (
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const rowSlotURL = "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec"

func rowStatus(verbs ...string) plugin.Status {
	st := demoStatus()
	perm := manifest.PermDockerControl
	st.Manifest.Permissions = append(st.Manifest.Permissions, perm)
	st.Manifest.PermScopes = map[manifest.Permission]manifest.PermScope{perm: {Verbs: verbs}}
	st.Granted = st.Manifest.Permissions
	st.Manifest.Contributes.Actions = nil
	for _, v := range verbs {
		st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions,
			manifest.ActionDecl{ID: v, Label: "Do " + v, MinRole: manifest.RoleAdmin, Mutating: true, Permission: perm, Verb: v})
	}
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions, manifest.ActionDecl{ID: "look", Label: "Look", MinRole: manifest.RoleViewer})
	st.Manifest.Contributes.Slots = append(st.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "sec", Title: "Sec", MinRole: manifest.RoleViewer})
	return st
}

func rowEnv(t *testing.T, table *protocol.TableWidget, verbs ...string) (*pluginEnv, *fakeManager) {
	m := newFakeManager(rowStatus(verbs...))
	m.offers = []plugin.SlotOffer{{PluginID: "demo", PluginName: "Demo Plugin", Slot: manifest.SlotContainerSection, SlotID: "sec", Title: "Sec", MinRole: manifest.RoleViewer}}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetTable, Table: table}}}, nil
	}
	e := newPluginEnv(t, m)
	cfg := config.Default()
	cfg.Name = "attic-pi"
	e.d.Cfg = func() *config.Config { return cfg }
	e.h = newHandler(e.d)
	return e, m
}

func twoRowTable() *protocol.TableWidget {
	return &protocol.TableWidget{Columns: []string{"name", "state"}, Rows: [][]string{{"demo-db", "up"}, {"demo-db", "up"}},
		RowActions: [][]string{{"restart", "stop"}, {"restart", "stop"}}, RowTargets: []string{"demo-db", "demo-web"}}
}

var (
	formRE   = regexp.MustCompile(`(?s)<form .*?</form>`)
	hiddenRE = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
	runRE    = regexp.MustCompile(`This runs <code>([^<]*)</code> on <b>([^<]*)</b>`)
)

type renderedForm struct {
	hidden map[string]string
	runs   string
}

func formsIn(body string) []renderedForm {
	var out []renderedForm
	for _, f := range formRE.FindAllString(body, -1) {
		rf := renderedForm{hidden: map[string]string{}}
		for _, m := range hiddenRE.FindAllStringSubmatch(f, -1) {
			rf.hidden[m[1]] = html.UnescapeString(m[2])
		}
		if m := runRE.FindStringSubmatch(f); m != nil {
			rf.runs = html.UnescapeString(m[1] + " on " + m[2])
		}
		out = append(out, rf)
	}
	return out
}

func (f renderedForm) post(a sessionRig) *testResponse {
	vals := map[string][]string{"confirmed": {"1"}}
	for k, v := range f.hidden {
		vals[k] = []string{v}
	}
	rr := a.post("/plugins/action", vals)
	return &testResponse{code: rr.Code, body: rr.Body.String()}
}

type testResponse struct {
	code int
	body string
}

func TestTableRowActionsRender(t *testing.T) {
	e, _ := rowEnv(t, twoRowTable(), "restart", "stop")
	fs := formsIn(e.get(RoleAdmin, rowSlotURL).Body.String())
	if len(fs) != 4 {
		t.Fatalf("want 4 forms, got %d", len(fs))
	}
	want := []struct{ action, target string }{{"restart", "demo-db"}, {"stop", "demo-db"}, {"restart", "demo-web"}, {"stop", "demo-web"}}
	for i, w := range want {
		f := fs[i]
		if f.hidden["action"] != w.action || f.hidden["param.target"] != w.target || f.hidden["nonce"] == "" {
			t.Errorf("form %d: %+v", i, f.hidden)
		}
		if f.runs != "docker.control "+w.action+" on "+w.target {
			t.Errorf("form %d host text %q", i, f.runs)
		}
	}
}

func TestTableRowActionsValidation(t *testing.T) {
	rows := func(n int) [][]string {
		r := make([][]string, n)
		for i := range r {
			r[i] = []string{"x"}
		}
		return r
	}
	acts := func(n int, ids ...string) [][]string {
		a := make([][]string, n)
		for i := range a {
			a[i] = ids
		}
		return a
	}
	tgts := func(n int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = fmt.Sprintf("c%d", i)
		}
		return s
	}
	cases := map[string]*protocol.TableWidget{
		"targets short":  {Rows: rows(2), RowActions: acts(2, "restart"), RowTargets: tgts(1)},
		"actions short":  {Rows: rows(2), RowActions: acts(1, "restart"), RowTargets: tgts(2)},
		"targets only":   {Rows: rows(2), RowTargets: tgts(2)},
		"201 rows":       {Rows: rows(201), RowActions: acts(201, "restart"), RowTargets: tgts(201)},
		"5 actions":      {Rows: rows(1), RowActions: acts(1, "restart", "stop", "restart", "stop", "restart"), RowTargets: tgts(1)},
		"undeclared":     {Rows: rows(1), RowActions: acts(1, "nuke"), RowTargets: tgts(1)},
		"newline target": {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{"a\nb"}},
		"empty target":   {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{""}},
		"long target":    {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{strings.Repeat("a", 201)}},
		"non-ascii":      {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{"dé"}},
		"leading space":  {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{" web"}},
		"trailing space": {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{"web "}},
		"double space":   {Rows: rows(1), RowActions: acts(1, "restart"), RowTargets: []string{"a  b"}},
	}
	for name, tb := range cases {
		t.Run(name, func(t *testing.T) {
			e, _ := rowEnv(t, tb, "restart", "stop")
			body := e.get(RoleAdmin, rowSlotURL).Body.String()
			mustContain(t, body, "plugin-error", "returned an invalid view")
			mustNotContain(t, body, "<form")
		})
	}
	ok := &protocol.TableWidget{Rows: rows(200), RowActions: acts(200, "restart", "stop", "restart", "stop"), RowTargets: tgts(200)}
	ok.RowTargets[0] = strings.Repeat("a", 200)
	e, _ := rowEnv(t, ok, "restart", "stop")
	mustNotContain(t, e.get(RoleAdmin, rowSlotURL).Body.String(), "plugin-error")
}

func TestTableRowActionsHiddenFromViewer(t *testing.T) {
	e, _ := rowEnv(t, twoRowTable(), "restart", "stop")
	for _, role := range []Role{RoleViewer, RoleResponder} {
		body := e.get(role, rowSlotURL).Body.String()
		mustContain(t, body, `<td data-label="name">demo-db</td>`)
		mustNotContain(t, body, "<form", "<th></th>", "pw-row-actions", "An admin runs this action")
	}
	tb := twoRowTable()
	tb.RowActions[0] = []string{"look", "restart"}
	e2, _ := rowEnv(t, tb, "restart", "stop")
	fs := formsIn(e2.get(RoleViewer, rowSlotURL).Body.String())
	if len(fs) != 1 || fs[0].hidden["action"] != "look" || fs[0].hidden["param.target"] != "demo-db" {
		t.Fatalf("viewer forms: %+v", fs)
	}
}

func TestTableWithoutRowActionsUnchanged(t *testing.T) {
	st := demoStatus()
	got := string(renderWidgets(st, []protocol.Widget{{Kind: protocol.WidgetTable, Title: "T", Table: &protocol.TableWidget{Columns: []string{"a", "<b>"}, Rows: [][]string{{"1", "2"}, {"3"}}}}}, widgetCtx{Role: manifest.RoleAdmin}))
	want := `<div class="plugin-slot" data-plugin="demo"><div class="panel plugin-widget pw-table"><div class="head"><span class="eyebrow">T</span></div><div class="plugin-table-wrap"><table class="cards"><thead><tr><th>a</th><th>&lt;b&gt;</th></tr></thead><tbody><tr><td data-label="a">1</td><td data-label="&lt;b&gt;">2</td></tr><tr><td data-label="a">3</td></tr></tbody></table></div></div></div>`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTicketedFormAlwaysNamesTarget(t *testing.T) {
	e, m := rowEnv(t, nil, "restart", "stop")
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart"}},
			{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"name"}, Rows: [][]string{{"demo-db"}}, RowActions: [][]string{{"stop"}}, RowTargets: []string{"demo-web"}}},
			{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "restart", Fields: []protocol.FormField{{Name: "reason", Type: "string"}}}},
		}}, nil
	}
	fs := formsIn(e.get(RoleAdmin, rowSlotURL+"&container=web-1").Body.String())
	if len(fs) != 3 {
		t.Fatalf("want 3 forms, got %d", len(fs))
	}
	for i, want := range []string{"docker.control restart on web-1", "docker.control stop on demo-web", "docker.control restart on web-1"} {
		if fs[i].runs != want {
			t.Errorf("form %d host text %q, want %q", i, fs[i].runs, want)
		}
	}
	if fs[1].hidden["param.target"] != "demo-web" || fs[1].hidden["container"] != "" {
		t.Errorf("row form: %+v", fs[1].hidden)
	}
}

func TestTicketedFormWithTargetFieldIsRefused(t *testing.T) {
	e, m := rowEnv(t, nil, "restart")
	form := func(action string) {
		m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
			return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: action, Fields: []protocol.FormField{{Name: "target", Type: "string", Value: "cache"}}}}}}, nil
		}
	}
	form("restart")
	body := e.get(RoleAdmin, rowSlotURL).Body.String()
	mustContain(t, body, "plugin-error", "returned an invalid view")
	mustNotContain(t, body, "<form", "the target you enter")
	form("look")
	body = e.get(RoleAdmin, rowSlotURL).Body.String()
	mustContain(t, body, `<form`, `name="param.target" value="cache"`)
	mustNotContain(t, body, "plugin-error")
}

func TestRowActionSendsWhatWasShown(t *testing.T) {
	e, m := rowEnv(t, twoRowTable(), "restart", "stop")
	var got protocol.UIActionRequest
	m.actionFn = func(r protocol.UIActionRequest) (protocol.ActionResult, error) {
		got = r
		return protocol.ActionResult{OK: true}, nil
	}
	a := e.as(RoleAdmin)
	fs := formsIn(a.get(rowSlotURL + "&container=web-1"))
	if rr := fs[2].post(a); rr.code != http.StatusOK {
		t.Fatalf("post: %d %s", rr.code, rr.body)
	}
	if shown := string(got.Permission) + " " + got.Verb + " on " + got.Target; shown != fs[2].runs || got.Target != "demo-web" {
		t.Fatalf("sent %q, shown %q", shown, fs[2].runs)
	}
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrActionMismatch
	}
	rr := fs[3].post(a)
	mustContain(t, rr.body, html.EscapeString(protocol.ErrActionMismatch.Error()))
}

func TestRowActionsDoNotEvictNonces(t *testing.T) {
	verbs := []string{"start", "stop", "restart", "pause"}
	tb := &protocol.TableWidget{Columns: []string{"name"}}
	for i := 0; i < protocol.MaxActionRows; i++ {
		tb.Rows = append(tb.Rows, []string{"c"})
		tb.RowActions = append(tb.RowActions, verbs)
		tb.RowTargets = append(tb.RowTargets, fmt.Sprintf("c%d", i))
	}
	e, m := rowEnv(t, tb, verbs...)
	a := e.as(RoleAdmin)
	first := formsIn(a.get(rowSlotURL))
	if len(first) != 800 {
		t.Fatalf("forms: %d", len(first))
	}
	for i := 0; i < 9; i++ {
		a.get(rowSlotURL)
	}
	if rr := first[0].post(a); rr.code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("first form of first render: %d %s", rr.code, rr.body)
	}
}

func TestNonceBoundToTargetAndSingleUse(t *testing.T) {
	e, m := rowEnv(t, twoRowTable(), "restart", "stop")
	a := e.as(RoleAdmin)
	fs := formsIn(a.get(rowSlotURL))
	if rr := fs[0].post(a); rr.code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("first: %d", rr.code)
	}
	if rr := fs[0].post(a); rr.code != http.StatusConflict || len(m.actions) != 1 {
		t.Fatalf("replay: %d", rr.code)
	}
	swapped := renderedForm{hidden: map[string]string{}}
	for k, v := range fs[1].hidden {
		swapped.hidden[k] = v
	}
	swapped.hidden["param.target"] = "demo-web"
	if rr := swapped.post(a); rr.code != http.StatusConflict || len(m.actions) != 1 {
		t.Fatalf("row a nonce with row b target: %d", rr.code)
	}
	b := e.as(RoleAdmin)
	other := renderedForm{hidden: map[string]string{}}
	for k, v := range fs[3].hidden {
		other.hidden[k] = v
	}
	if rr := other.post(b); rr.code != http.StatusConflict || len(m.actions) != 1 {
		t.Fatalf("another session: %d", rr.code)
	}
	if rr := fs[3].post(a); rr.code != http.StatusOK || len(m.actions) != 2 {
		t.Fatalf("own session after refusals: %d", rr.code)
	}
}

func TestTicketedActionParamTargetChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		action, target string
		ok             bool
	}{
		"plain":           {"restart", "demo-web", true},
		"inner space":     {"restart", "a b", true},
		"leading space":   {"restart", " demo-web", false},
		"trailing space":  {"restart", "demo-web ", false},
		"double space":    {"restart", "a  b", false},
		"newline":         {"restart", "a\nb", false},
		"non-ascii":       {"restart", "dé", false},
		"empty":           {"restart", "", false},
		"non-ticketed ok": {"look", " a  b ", true},
	} {
		t.Run(name, func(t *testing.T) {
			e, m := rowEnv(t, nil, "restart")
			m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
				return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: tc.action, Params: map[string]string{"target": tc.target}}}}}, nil
			}
			body := e.get(RoleAdmin, rowSlotURL).Body.String()
			if got := !strings.Contains(body, "plugin-error"); got != tc.ok {
				t.Fatalf("rendered=%v want %v:\n%s", got, tc.ok, body)
			}
		})
	}
}

func TestNonceBoundToManifestVerb(t *testing.T) {
	e, m := rowEnv(t, twoRowTable(), "restart", "stop")
	a := e.as(RoleAdmin)
	fs := formsIn(a.get(rowSlotURL))
	st := rowStatus("restart", "stop", "kill")
	for i := range st.Manifest.Contributes.Actions {
		if st.Manifest.Contributes.Actions[i].ID == "restart" {
			st.Manifest.Contributes.Actions[i].Verb = "kill"
		}
	}
	m.statuses["demo"] = st
	if rr := fs[0].post(a); rr.code != http.StatusConflict || len(m.actions) != 0 {
		t.Fatalf("restart nonce accepted as kill: %d", rr.code)
	}
}
