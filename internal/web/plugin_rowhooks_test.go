package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func hookStatus(id, name string, actions ...string) plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name = id, id, name
	st.Manifest.HostAPI = "^1.5"
	st.Manifest.Contributes.Actions = nil
	for _, a := range actions {
		st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions, manifest.ActionDecl{ID: a, Label: strings.ToUpper(a[:1]) + a[1:], MinRole: manifest.RoleAdmin, Mutating: true})
	}
	return st
}

func hookAction(pid, name, id, label string) plugin.RowAction {
	return plugin.RowAction{PluginID: pid, PluginName: name, SlotID: id, ActionID: id, Label: label, Mutating: true}
}

func monitoringHookEnv(t *testing.T, m plugin.Manager, fm *fakeManager) *pluginEnv {
	t.Helper()
	d := monitoringTestDeps(t)
	v := monitoringTestView()
	v.Processes[0].StartTicks = 777
	v.Containers = []MonitoringContainerView{
		{Name: "web", State: "running", CPUPct: 3, MemMiB: 64, HasStats: true},
		{Name: "db", State: "exited"},
	}
	d.API = fakeAPI{monitoring: v}
	d.Plugins = func() plugin.Manager { return m }
	return &pluginEnv{t: t, d: d, h: newHandler(d), m: fm, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
}

func containersPlugin() (*fakeManager, plugin.RowHooksResult) {
	m := newFakeManager(hookStatus("containers", "Container control", "start", "stop", "restart"))
	res := plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{
		"web": {hookAction("containers", "Container control", "stop", "Stop"), hookAction("containers", "Container control", "restart", "Restart")},
		"db":  {hookAction("containers", "Container control", "start", "Start")},
	}}
	return m, res
}

func tableOf(body, id string) string {
	i := strings.Index(body, `<table id="`+id+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], `</table>`)
	return body[i : i+j]
}

func rowOf(table, name string) string {
	i := strings.Index(table, `data-name="`+name+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(table[i:], `</tr>`)
	return table[i : i+j]
}

func TestMonitoringRowsCarryPluginActions(t *testing.T) {
	m, res := containersPlugin()
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return res, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	tbl := tableOf(body, "tbl-containers")
	if !strings.Contains(tbl, `<th class="rh-actions"`) {
		t.Fatalf("admin containers table has no actions th:\n%s", tbl)
	}
	web := rowOf(tbl, "web")
	if n := strings.Count(web, `<td class="card-actions`); n != 1 {
		t.Fatalf("web row has %d card-actions cells:\n%s", n, web)
	}
	hrefs := regexp.MustCompile(`href="(/plugins/confirm\?[^"]+)"`).FindAllStringSubmatch(web, -1)
	if len(hrefs) != 2 {
		t.Fatalf("web row has %d action links, want 2:\n%s", len(hrefs), web)
	}
	for i, want := range []string{"stop", "restart"} {
		u, err := url.Parse(html.UnescapeString(hrefs[i][1]))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Get("plugin") != "containers" || q.Get("action") != want || q.Get("container") != "web" || q.Get("target") != "web" {
			t.Errorf("link %d = %v", i, q)
		}
	}
	if !strings.Contains(rowOf(tbl, "db"), "action=start") {
		t.Errorf("db row lost its start action")
	}
	for _, id := range []string{"tbl-services", "tbl-proc", "tbl-fs"} {
		if strings.Contains(tableOf(body, id), "card-actions") || strings.Contains(tableOf(body, id), "rh-actions") {
			t.Errorf("%s has an actions cell", id)
		}
	}

	body = e.get(RoleViewer, "/monitoring").Body.String()
	if strings.Contains(tableOf(body, "tbl-containers"), "card-actions") || strings.Contains(tableOf(body, "tbl-containers"), "rh-actions") {
		t.Errorf("viewer table carries an actions cell although the daemon returned admin actions")
	}
}

func TestActionsOnlyTableIsMarkedForRefresh(t *testing.T) {
	m, res := containersPlugin()
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return res, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	open := regexp.MustCompile(`<table id="tbl-containers"[^>]*>`).FindString(body)
	if !strings.Contains(open, " data-rh") || strings.Contains(open, "data-rowcells") {
		t.Fatalf("actions-only table: %s", open)
	}
	if o := regexp.MustCompile(`<table id="tbl-services"[^>]*>`).FindString(body); strings.Contains(o, "data-rh") {
		t.Fatalf("table without hooks is marked: %s", o)
	}
	js, _ := os.ReadFile("assets/app.js")
	if !strings.Contains(string(js), "table[data-rh][id]") {
		t.Fatal("swTableRefresh does not key on data-rh")
	}
}

func TestRowCellWithUnknownToneIsBlanked(t *testing.T) {
	m, res := containersPlugin()
	res.Columns = []plugin.RowColumn{{PluginID: "containers", PluginName: "Container control", SlotID: "c", Title: "Logs", Cells: map[string]protocol.Cell{"web": {Text: "evil", Tone: `x" onclick="y`}, "db": {Text: "fine", Tone: "warn"}}}}
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return res, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	tbl := tableOf(e.get(RoleAdmin, "/monitoring").Body.String(), "tbl-containers")
	if strings.Contains(rowOf(tbl, "web"), "evil") || !strings.Contains(rowOf(tbl, "db"), "fine") {
		t.Fatalf("a cell with an unknown tone is shown, or a good one lost:\n%s", tbl)
	}
}

func TestMonitoringAsksWithRoleStateAndKeys(t *testing.T) {
	m, res := containersPlugin()
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) { return res, nil }
	e := monitoringHookEnv(t, m, m)
	e.get(RoleResponder, "/monitoring")
	got := map[string]plugin.RowHooksRequest{}
	for _, r := range m.hooksReqs {
		got[r.Object] = r
	}
	c := got["container"]
	if c.Role != manifest.RoleResponder || len(c.Rows) != 2 || c.Rows[0] != (protocol.RowRef{Key: "web", State: "running", Name: "web"}) || c.Rows[1].State != "exited" {
		t.Errorf("container request = %+v", c)
	}
	if s := got["service"]; len(s.Rows) != 1 || s.Rows[0].Key != "sw-good.service" || s.Rows[0].State != "active" {
		t.Errorf("service request = %+v", s)
	}
	p := got["process"]
	if len(p.Rows) != 1 || p.Rows[0].Key != "4242:777" || p.Rows[0].Name != "sw-proc" {
		t.Errorf("process request = %+v", p)
	}
}

func columnPlugin(cells map[string]protocol.Cell, failing bool) plugin.RowColumn {
	return plugin.RowColumn{PluginID: "containers", PluginName: "Container control", SlotID: "logs", Title: "Log matches", Align: "end", Cells: cells, Failing: failing}
}

func TestMonitoringColumns(t *testing.T) {
	m, res := containersPlugin()
	cell := map[string]protocol.Cell{"web": {Text: "12", Tone: "warn"}}
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		switch r.Object {
		case "container":
			out := res
			out.Columns = []plugin.RowColumn{columnPlugin(cell, false)}
			return out, nil
		case "service":
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{columnPlugin(map[string]protocol.Cell{"sw-good.service": {Text: "svc"}}, false)}}, nil
		case "process":
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{columnPlugin(map[string]protocol.Cell{"4242:777": {Text: "proc"}}, false)}}, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	tbl := tableOf(body, "tbl-containers")
	head := tbl[:strings.Index(tbl, "</thead>")]
	iNet, iCol, iAct := strings.Index(head, "Net I/O"), strings.Index(head, "Log matches"), strings.Index(head, "rh-actions")
	if !(iNet < iCol && iCol < iAct) {
		t.Errorf("header order wrong (net %d, col %d, actions %d):\n%s", iNet, iCol, iAct, head)
	}
	web, db := rowOf(tbl, "web"), rowOf(tbl, "db")
	if !regexp.MustCompile(`<td[^>]*class="num" data-label="Log matches"[^>]*>.*tone-warn.*12`).MatchString(web) {
		t.Errorf("web cell missing:\n%s", web)
	}
	if !regexp.MustCompile(`<td[^>]*class="num" data-label="Log matches"[^>]*><span class="note mono">-</span></td>`).MatchString(db) {
		t.Errorf("db cell is not the em-dash:\n%s", db)
	}
	if !strings.Contains(tableOf(body, "tbl-services"), `data-label="Log matches"`) || !strings.Contains(tableOf(body, "tbl-services"), ">svc<") {
		t.Errorf("service column missing")
	}
	if !strings.Contains(tableOf(body, "tbl-proc"), ">proc<") {
		t.Errorf("process column missing")
	}
	if strings.Contains(body, "data-rowcells-load") || !strings.Contains(tbl, `data-rowcells="/plugins/rowcells?object=container"`) {
		t.Errorf("a fully cached render asks for a re-read, or cannot reload after an action")
	}
}

func TestMonitoringFailingColumnAndColdRefresh(t *testing.T) {
	m, _ := containersPlugin()
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{columnPlugin(nil, true)}}, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	tbl := tableOf(body, "tbl-containers")
	if !regexp.MustCompile(`<th[^>]*>Log matches<span class="led warn" title="Container control did not answer"></span></th>`).MatchString(tbl) {
		t.Errorf("failing header:\n%s", tbl)
	}
	if strings.Contains(tbl, "data-rowcells-load") {
		t.Errorf("a failing column is not a cold cache")
	}

	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{columnPlugin(nil, false)}}, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	body = e.get(RoleAdmin, "/monitoring").Body.String()
	tbl = tableOf(body, "tbl-containers")
	if !strings.Contains(tbl, `data-rowcells="/plugins/rowcells?object=container" data-rowcells-load`) {
		t.Errorf("a cold column does not ask for a re-read:\n%s", tbl[:400])
	}
}

func TestRowCellsEndpoint(t *testing.T) {
	m, res := containersPlugin()
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		out := res
		out.Columns = []plugin.RowColumn{columnPlugin(map[string]protocol.Cell{"web": {Text: "9"}}, false)}
		return out, nil
	}
	e := monitoringHookEnv(t, m, m)
	page := e.get(RoleAdmin, "/monitoring").Body.String()
	id := regexp.MustCompile(`<td[^>]*id="(rc-[^"]+)"[^>]*data-label="Log matches"`).FindStringSubmatch(rowOf(tableOf(page, "tbl-containers"), "web"))
	if id == nil {
		t.Fatalf("page cell has no id:\n%s", rowOf(tableOf(page, "tbl-containers"), "web"))
	}
	rr := e.get(RoleAdmin, "/plugins/rowcells?object=container&keys=web")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	b := rr.Body.String()
	if !strings.Contains(b, `id="`+id[1]+`"`) || !strings.Contains(b, `hx-swap-oob="outerHTML"`) || !strings.Contains(b, ">9<") {
		t.Errorf("rowcells body:\n%s", b)
	}
	if strings.Contains(b, "db") || strings.Contains(b, "<html") || strings.Contains(b, "plugin-confirm") {
		t.Errorf("rowcells answered for rows that were not asked for or with a page:\n%s", b)
	}
	for _, bad := range []string{"/plugins/rowcells?object=alert", "/plugins/rowcells", "/plugins/rowcells?object=container&keys=" + strings.Repeat("x", 300)} {
		if got := e.get(RoleAdmin, bad); got.Code != http.StatusOK && got.Code != http.StatusBadRequest || strings.Contains(got.Body.String(), "<td") {
			t.Errorf("%s -> %d %q", bad, got.Code, got.Body.String())
		}
	}
	if rr := e.get(RoleAdmin, "/plugins/rowcells?object=bogus"); rr.Code != http.StatusBadRequest {
		t.Errorf("unknown object -> %d", rr.Code)
	}
}

type slowHooks struct {
	*fakeManager
	d time.Duration
	n atomic.Int32
}

func (s *slowHooks) RowHooks(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	s.n.Add(1)
	time.Sleep(s.d)
	return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"web": {hookAction("containers", "Container control", "stop", "Stop")}}}, nil
}

func TestCorePageSurvivesHookFailure(t *testing.T) {
	fm := newFakeManager(hookStatus("containers", "Container control", "stop"))
	golden := monitoringCore(t, monitoringHookEnv(t, fm, fm).get(RoleAdmin, "/monitoring").Body.String())

	slow := &slowHooks{fakeManager: fm, d: 3 * time.Second}
	e := monitoringHookEnv(t, slow, fm)
	start := time.Now()
	rr := e.get(RoleAdmin, "/monitoring")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	if el := time.Since(start); el > 600*time.Millisecond {
		t.Errorf("page waited %v for a plugin", el)
	}
	if got := monitoringCore(t, rr.Body.String()); got != golden {
		t.Errorf("core page changed while hooks timed out:\n%s", got)
	}

	fm.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{}, fmt.Errorf("boom")
	}
	rr = monitoringHookEnv(t, fm, fm).get(RoleAdmin, "/monitoring")
	if rr.Code != http.StatusOK || monitoringCore(t, rr.Body.String()) != golden {
		t.Errorf("failing hooks changed the page: %d", rr.Code)
	}
}

func TestInlineAndMore(t *testing.T) {
	m := newFakeManager(hookStatus("containers", "Container control", "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9", "a10"))
	mk := func(n int) []plugin.RowAction {
		var out []plugin.RowAction
		for i := 1; i <= n; i++ {
			out = append(out, hookAction("containers", "Container control", fmt.Sprintf("a%d", i), fmt.Sprintf("Act%d", i)))
		}
		return out
	}
	rows := map[string][]plugin.RowAction{"web": mk(5), "db": mk(10)}
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			return plugin.RowHooksResult{Actions: rows}, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	tbl := tableOf(e.get(RoleAdmin, "/monitoring").Body.String(), "tbl-containers")
	web, db := rowOf(tbl, "web"), rowOf(tbl, "db")
	menu := func(row string) string {
		i := strings.Index(row, `<details class="rh-more"`)
		if i < 0 {
			return ""
		}
		return row[i:]
	}
	if got := strings.Count(web, "pw-open") - strings.Count(menu(web), "pw-open"); got != 2 {
		t.Errorf("web inline buttons = %d, want 2", got)
	}
	if got := strings.Count(menu(web), "pw-open"); got != 3 {
		t.Errorf("web More has %d, want 3:\n%s", got, web)
	}
	if !strings.Contains(menu(web), "<summary") || !strings.Contains(menu(web), "More") {
		t.Errorf("no More summary")
	}
	if got := strings.Count(db, "pw-open"); got != 8 {
		t.Errorf("db shows %d actions, want the 8 cap", got)
	}
	if strings.Contains(db, "action=a9") || strings.Contains(db, "action=a10") {
		t.Errorf("actions past the cap leaked")
	}
	two := newFakeManager(hookStatus("containers", "Container control", "a1", "a2"))
	two.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"web": mk(2)}}, nil
	}
	e2 := monitoringHookEnv(t, two, two)
	if strings.Contains(tableOf(e2.get(RoleAdmin, "/monitoring").Body.String(), "tbl-containers"), "rh-more") {
		t.Errorf("two actions got a More menu")
	}
}

func TestSameLabelTwoPlugins(t *testing.T) {
	m := newFakeManager(hookStatus("a", "Alpha tools", "restart"), hookStatus("b", "Beta tools", "restart"))
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object != "container" {
			return plugin.RowHooksResult{}, nil
		}
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"web": {hookAction("a", "Alpha tools", "restart", "Restart"), hookAction("b", "Beta tools", "restart", "Restart")}}}, nil
	}
	e := monitoringHookEnv(t, m, m)
	web := rowOf(tableOf(e.get(RoleAdmin, "/monitoring").Body.String(), "tbl-containers"), "web")
	for _, want := range []string{`aria-label="Restart (Alpha tools)"`, `aria-label="Restart (Beta tools)"`, `title="From Alpha tools"`, `title="From Beta tools"`} {
		if !strings.Contains(web, want) {
			t.Errorf("missing %s:\n%s", want, web)
		}
	}
}

func TestRowHookStringsEscaped(t *testing.T) {
	const evil = "<img src=x onerror=1>"
	st := hookStatus("containers", evil, "stop")
	st.Manifest.Contributes.Actions[0].Label = evil
	m := newFakeManager(st)
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object != "container" {
			return plugin.RowHooksResult{}, nil
		}
		return plugin.RowHooksResult{
			Actions: map[string][]plugin.RowAction{"web": {hookAction("containers", evil, "stop", evil)}},
			Columns: []plugin.RowColumn{{PluginID: "containers", PluginName: evil, SlotID: "c", Title: evil, Cells: map[string]protocol.Cell{"web": {Text: evil}}}},
		}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	if strings.Contains(tableOf(body, "tbl-containers"), "<img") {
		t.Errorf("unescaped markup in the table:\n%s", tableOf(body, "tbl-containers"))
	}
	if !strings.Contains(tableOf(body, "tbl-containers"), "&lt;img src=x onerror=1&gt;") {
		t.Errorf("escaped text missing")
	}
}

func TestRowHookBidiRefused(t *testing.T) {
	st := hookStatus("containers", "Container\u202e control", "stop")
	st.Manifest.Contributes.Actions[0].Label = "St\u0085op"
	m := newFakeManager(st)
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object != "container" {
			return plugin.RowHooksResult{}, nil
		}
		return plugin.RowHooksResult{
			Actions: map[string][]plugin.RowAction{"web": {hookAction("containers", "Container\u202e control", "stop", "St\u0085op")}},
			Columns: []plugin.RowColumn{{PluginID: "containers", PluginName: "Container\u202e control", SlotID: "c", Title: "Lo\u202egs", Cells: map[string]protocol.Cell{"web": {Text: "a\u202eb"}, "db": {Text: "x\u0085y"}}}},
		}, nil
	}
	e := monitoringHookEnv(t, m, m)
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	for _, r := range []rune{'\u202e', '\u0085'} {
		if strings.ContainsRune(body, r) {
			t.Errorf("control %U reached the page", r)
		}
	}
}

func TestDrawerActionsFragment(t *testing.T) {
	st15 := hookStatus("containers", "Container control", "stop", "restart")
	legacy := demoStatus()
	legacy.Manifest.HostAPI = "^1.3"
	legacy.Manifest.Contributes.Slots = append(legacy.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Restart", MinRole: manifest.RoleAdmin})
	m := newFakeManager(st15, legacy)
	m.offers = []plugin.SlotOffer{
		{PluginID: "containers", PluginName: "Container control", Slot: manifest.SlotContainerAction, SlotID: "stop", Title: "Stop", MinRole: manifest.RoleAdmin},
		{PluginID: "demo", PluginName: "Demo Plugin", Slot: manifest.SlotContainerAction, SlotID: "restart", Title: "Restart", MinRole: manifest.RoleAdmin},
	}
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"web": {hookAction("containers", "Container control", "stop", "Stop"), hookAction("containers", "Container control", "restart", "Restart")}}}, nil
	}
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart"}}}}, nil
	}
	e := newPluginEnv(t, m)
	rr := e.get(RoleAdmin, "/plugins/slot?slot=container.action&container=web&state=running")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	b := rr.Body.String()
	if len(m.hooksReqs) != 1 || m.hooksReqs[0].Object != "container" || len(m.hooksReqs[0].Rows) != 1 || m.hooksReqs[0].Rows[0].State != "running" {
		t.Errorf("hook requests = %+v", m.hooksReqs)
	}
	if len(m.renders) != 0 {
		t.Errorf("the fragment called a plugin: %v", m.renders)
	}
	if strings.Count(b, "pw-open") != 2 || !strings.Contains(b, "action=stop") || !strings.Contains(b, "action=restart") {
		t.Errorf("fragment:\n%s", b)
	}
	ph := regexp.MustCompile(`hx-get="([^"]*plugin=demo[^"]*)"`).FindStringSubmatch(b)
	if ph == nil || regexp.MustCompile(`hx-get="[^"]*plugin=containers`).MatchString(b) {
		t.Fatalf("legacy plugin has no placeholder, or the 1.5 plugin has one:\n%s", b)
	}
	lb := e.get(RoleAdmin, html.UnescapeString(ph[1])).Body.String()
	if len(m.renders) != 1 || m.renders[0].PluginID != "demo" || !strings.Contains(lb, "pw-open") {
		t.Errorf("legacy slot: renders %v body %s", m.renders, lb)
	}
	if strings.Contains(b, "pw-run") || strings.Contains(b, "data-confirm") {
		t.Errorf("inline confirm in the fragment")
	}
	if !strings.Contains(b, `data-src="`) || !strings.Contains(b, "plugin-drawer-actions") {
		t.Errorf("fragment cannot refresh itself:\n%s", b)
	}

	if rr := e.get(RoleViewer, "/plugins/slot?slot=container.action&container=web"); strings.Contains(rr.Body.String(), "pw-open") {
		t.Errorf("viewer got action buttons")
	}
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) { return plugin.RowHooksResult{}, nil }
	m.offers = m.offers[:1]
	if rr := e.get(RoleAdmin, "/plugins/slot?slot=container.action&container=web"); strings.TrimSpace(rr.Body.String()) != "" {
		t.Errorf("an empty actions slot should be omitted, got %q", rr.Body.String())
	}
}

func TestRowCellClickGuard(t *testing.T) {
	js := readAsset(t, "app.js")
	if !strings.Contains(js, `closest('.pick, td.card-actions')`) && !strings.Contains(js, `closest('td.card-actions')`) {
		t.Errorf("row click handler does not ignore td.card-actions")
	}
}

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := assetsFS.ReadFile("assets/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPluginActionsRuleIsScoped(t *testing.T) {
	css := readAsset(t, "style.css")
	if strings.Contains(css, ".plugin-actions{display:contents}") {
		t.Errorf("the global .plugin-actions rule breaks the integration pages")
	}
	if !strings.Contains(css, ".plugin-drawer-actions{display:contents}") {
		t.Errorf("drawer fragment rule missing")
	}
}

func TestDrawerShowsDisabledAction(t *testing.T) {
	st := hookStatus("containers", "Container control", "start", "stop")
	st.Manifest.Contributes.Actions[0].Permission = manifest.PermDockerControl
	st.Manifest.Contributes.Actions[0].Verb = "start"
	st.Manifest.Contributes.Actions[1].Permission = manifest.PermDockerControl
	st.Manifest.Contributes.Actions[1].Verb = "stop"
	st.Granted = []manifest.Permission{manifest.PermDockerControl}
	m := newFakeManager(st)
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		ra := func(id, label string) plugin.RowAction {
			a := hookAction("containers", "Container control", id, label)
			a.Ticketed = true
			return a
		}
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"db": {ra("start", "Start"), ra("stop", "Stop")}}}, nil
	}
	m.refusalFn = func(r plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		if r.Action == "start" {
			return plugin.ActionRefusalResult{Reason: neverStartedReason, NeverStarted: true}, nil
		}
		return plugin.ActionRefusalResult{}, nil
	}
	e := newPluginEnv(t, m)
	b := e.get(RoleAdmin, "/plugins/slot?slot=container.action&container=db&state=exited").Body.String()
	dis := regexp.MustCompile(`<button[^>]*disabled[^>]*>Start</button>`).FindString(b)
	if dis == "" {
		t.Fatalf("Start is not a disabled button:\n%s", b)
	}
	if !strings.Contains(dis, "Trinetra cannot start db from here: Docker reports no network files for a container that has never run, so Trinetra cannot rule out that it shares its own network. Start it once with Docker.") {
		t.Errorf("disabled button lacks the reason: %s", dis)
	}
	const sentence = "Trinetra cannot start db from here: Docker reports no network files for a container that has never run, so Trinetra cannot rule out that it shares its own network. Start it once with Docker."
	vis := regexp.MustCompile(`<span class="note pw-reason" id="([^"]+)">([^<]*)</span>`).FindStringSubmatch(b)
	if vis == nil || vis[2] != sentence {
		t.Fatalf("the reason is not visible text:\n%s", b)
	}
	if !strings.Contains(dis, `aria-describedby="`+vis[1]+`"`) {
		t.Errorf("button does not point at the reason line: %s", dis)
	}
	if strings.Contains(strings.SplitN(b, "Start</button>", 2)[0], "action=start") {
		t.Errorf("a disabled button still links to the dialog")
	}
	if !strings.Contains(b, "action=stop") || !strings.Contains(b, `class="btn danger pw-open" href=`) {
		t.Errorf("an allowed action lost its link:\n%s", b)
	}
	if len(m.refusalReqs) != 2 || m.refusalReqs[0].Container != "db" {
		t.Errorf("refusal requests = %+v", m.refusalReqs)
	}

	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{}, protocol.ErrUnavailable
	}
	b = e.get(RoleAdmin, "/plugins/slot?slot=container.action&container=db&state=exited").Body.String()
	if strings.Contains(b, "disabled") || !strings.Contains(b, "action=start") {
		t.Errorf("an unavailable refusal check must leave the buttons enabled:\n%s", b)
	}
}

func TestDisabledButtonStyle(t *testing.T) {
	css := readAsset(t, "style.css")
	for _, want := range []string{".btn:disabled", "cursor:not-allowed", ".pw-reason"} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}

func TestDeepLinkWaitsForDOMContentLoaded(t *testing.T) {
	js := readAsset(t, "app.js")
	if strings.Contains(js, "addEventListener('load',open)") || !strings.Contains(js, "addEventListener('DOMContentLoaded',open)") {
		t.Errorf("the ?container= deep link must open on DOMContentLoaded")
	}
	if !strings.Contains(js, "e.key==='Escape'") || !strings.Contains(js, "details.rh-more[open]") {
		t.Errorf("Escape does not close the More menu")
	}
}
