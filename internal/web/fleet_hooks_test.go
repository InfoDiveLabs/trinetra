package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func fleetHookEnv(t *testing.T, m *fakeManager) *pluginEnv {
	t.Helper()
	d := fleetMasterDeps(t, fleetFiveNodeRoster())
	d.Plugins = func() plugin.Manager { return m }
	return &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
}

func costHooks() (*fakeManager, func(plugin.RowHooksRequest) (plugin.RowHooksResult, error)) {
	m := newFakeManager(hookStatus("assets", "Assets", "note"))
	fn := func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object != "node" {
			return plugin.RowHooksResult{}, nil
		}
		return plugin.RowHooksResult{
			Actions: map[string][]plugin.RowAction{"web1": {hookAction("assets", "Assets", "note", "Note")}},
			Columns: []plugin.RowColumn{{PluginID: "assets", PluginName: "Assets", SlotID: "cost", Title: "Cost", Align: "end", Cells: map[string]protocol.Cell{"web1": {Text: "$12"}, "self": {Text: "$3"}}}},
		}, nil
	}
	return m, fn
}

func fleetRowOf(body, id string) string {
	i := strings.Index(body, `data-node-id="`+id+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], `</tr>`)
	return body[i : i+j]
}

func TestFleetNodeColumnAndAction(t *testing.T) {
	m, fn := costHooks()
	m.hooksFn = fn
	e := fleetHookEnv(t, m)
	rr := e.get(RoleAdmin, "/fleet")
	body := rr.Body.String()
	tbl := tableOf(body, "fleet-nodes")
	head := tbl[:strings.Index(tbl, "</thead>")]
	if iLink, iCost := strings.Index(head, ">Link</th>"), strings.Index(head, ">Cost"); iLink < 0 || iCost < iLink || !strings.Contains(head, `<th class="rh-actions"`) {
		t.Fatalf("header order wrong:\n%s", head)
	}
	web1, web2 := fleetRowOf(tbl, "web1"), fleetRowOf(tbl, "web2")
	if !regexp.MustCompile(`<td[^>]*class="num" data-label="Cost"[^>]*>.*\$12`).MatchString(web1) {
		t.Errorf("web1 cost cell missing:\n%s", web1)
	}
	if !regexp.MustCompile(`data-label="Cost"[^>]*><span class="note mono">-</span></td>`).MatchString(web2) {
		t.Errorf("web2 cost cell is not the empty cell:\n%s", web2)
	}
	if n := strings.Count(web1, `<td class="card-actions`); n != 1 {
		t.Fatalf("web1 has %d card-actions cells:\n%s", n, web1)
	}
	href := regexp.MustCompile(`href="(/plugins/confirm\?[^"]+)"`).FindStringSubmatch(web1)
	if href == nil {
		t.Fatalf("no action link:\n%s", web1)
	}
	u, _ := url.Parse(html.UnescapeString(href[1]))
	if q := u.Query(); q.Get("plugin") != "assets" || q.Get("action") != "note" || q.Get("target") != "web1" || q.Get("node") != "" || q.Get("container") != "" {
		t.Errorf("link = %v", q)
	}
	if strings.Contains(web2, "pw-open") || !strings.Contains(web2, `<td class="card-actions rh-row-actions"></td>`) {
		t.Errorf("web2 should carry an empty actions cell:\n%s", web2)
	}
	if !strings.Contains(web1, `class="fleet-compare-check" value="web1"`) || !strings.Contains(web1, `<a href="/n/web1/">web1</a>`) {
		t.Errorf("compare checkbox or name link lost:\n%s", web1)
	}
	var req plugin.RowHooksRequest
	for _, r := range m.hooksReqs {
		if r.Object == "node" {
			req = r
		}
	}
	if req.Node != "" || req.Role != "admin" || len(req.Rows) != 5 {
		t.Fatalf("request = %+v", req)
	}
	if req.Rows[1] != (protocol.RowRef{Key: "web1", State: "online", Name: "web1"}) && req.Rows[0] != (protocol.RowRef{Key: "web1", State: "online", Name: "web1"}) {
		found := false
		for _, r := range req.Rows {
			found = found || r == protocol.RowRef{Key: "web1", State: "online", Name: "web1"}
		}
		if !found {
			t.Errorf("rows = %+v", req.Rows)
		}
	}

	pc := regexp.MustCompile(`hx-get="(/fleet/table\?[^"]*)"`).FindStringSubmatch(body)
	if pc == nil || !strings.Contains(pc[1], "pc=") {
		t.Fatalf("poll url carries no plugin column signature: %v", pc)
	}
	frag := e.get(RoleAdmin, html.UnescapeString(pc[1]))
	fb := frag.Body.String()
	if frag.Header().Get("HX-Refresh") != "" {
		t.Errorf("an unchanged column set forced a reload")
	}
	if !strings.Contains(fleetRowOf(fb, "web1"), `data-label="Cost"`) || !strings.Contains(fleetRowOf(fb, "web1"), "$12") || !strings.Contains(fb, "pc=") {
		t.Errorf("poll fragment dropped the column:\n%s", fb)
	}
	if !strings.Contains(fleetRowOf(fb, "web1"), "action=note") {
		t.Errorf("poll fragment dropped the action")
	}
}

func TestFleetPollReloadsWhenColumnsChange(t *testing.T) {
	m, fn := costHooks()
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) { return plugin.RowHooksResult{}, nil }
	e := fleetHookEnv(t, m)
	body := e.get(RoleAdmin, "/fleet").Body.String()
	if strings.Contains(body, "pc=") || strings.Contains(body, "rh-actions") {
		t.Fatalf("a page without plugin hooks carries hook markup")
	}
	m.hooksFn = fn
	rr := e.get(RoleAdmin, "/fleet/table?sort=name")
	if rr.Header().Get("HX-Refresh") != "true" {
		t.Errorf("a column that appeared after the page loaded did not ask for a reload")
	}
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) { return plugin.RowHooksResult{}, nil }
	if rr := e.get(RoleAdmin, "/fleet/table?sort=name"); rr.Header().Get("HX-Refresh") != "" || strings.Contains(rr.Body.String(), "rh-row-actions") {
		t.Errorf("no hooks, yet the fragment changed")
	}
}

func TestFleetPollKeepsActionsCellWhenRowsLoseActions(t *testing.T) {
	m, fn := costHooks()
	m.hooksFn = fn
	e := fleetHookEnv(t, m)
	body := e.get(RoleAdmin, "/fleet").Body.String()
	pc := regexp.MustCompile(`hx-get="(/fleet/table\?[^"]*)"`).FindStringSubmatch(body)
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		res, _ := fn(r)
		res.Actions = nil
		return res, nil
	}
	rr := e.get(RoleAdmin, html.UnescapeString(pc[1]))
	if rr.Header().Get("HX-Refresh") != "" || strings.Count(rr.Body.String(), `<td class="card-actions rh-row-actions"></td>`) != 5 {
		t.Errorf("rows must keep an empty actions cell so the header stays aligned:\n%s", rr.Body.String())
	}
}

func TestFleetPageSurvivesHookFailure(t *testing.T) {
	m, _ := costHooks()
	slow := &slowHooks{fakeManager: m, d: 3 * 1000 * 1000 * 1000}
	e := fleetHookEnv(t, m)
	e.d.Plugins = func() plugin.Manager { return slow }
	e.h = newHandler(e.d)
	rr := e.get(RoleAdmin, "/fleet")
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "rh-actions") || !strings.Contains(rr.Body.String(), "web2") {
		t.Errorf("fleet page = %d", rr.Code)
	}
}
