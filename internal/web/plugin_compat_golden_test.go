package web

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var volatileRE = regexp.MustCompile(`(name="(?:csrf_token|nonce)" value=")[^"]*`)

func legacyPlugin(id, api string) (*fakeManager, plugin.Status) {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name, st.Manifest.HostAPI = id, id, "Legacy "+id, api
	st.Manifest.Contributes.Slots = []manifest.SlotDecl{
		{Slot: manifest.SlotNavPage, ID: "main", Title: "Main", MinRole: manifest.RoleViewer},
		{Slot: manifest.SlotContainerAction, ID: "restart", Title: "Restart", MinRole: manifest.RoleAdmin},
		{Slot: manifest.SlotDashboardPanel, ID: "panel", Title: "Panel", MinRole: manifest.RoleViewer},
	}
	m := newFakeManager(st)
	for _, d := range st.Manifest.Contributes.Slots {
		m.offers = append(m.offers, plugin.SlotOffer{PluginID: id, PluginName: st.Manifest.Name, Slot: d.Slot, SlotID: d.ID, Title: d.Title, MinRole: d.MinRole})
	}
	m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetStat, Title: "Running", Stat: &protocol.StatWidget{Value: "3", Unit: "of 5", Tone: "ok"}},
			{Kind: protocol.WidgetTable, Title: "Containers", Table: &protocol.TableWidget{
				Columns: []string{"Name", "State"}, Rows: [][]string{{"web", "running"}, {"db", "exited"}},
				RowActions: [][]string{{"ping"}, {}}, RowTargets: []string{"web", "db"},
			}},
			{Kind: protocol.WidgetKV, Title: "Host", KV: &protocol.KVWidget{Items: []protocol.KV{{Key: "Engine", Value: "24.0"}}}},
			{Kind: protocol.WidgetStatus, Title: "Checks", Status: &protocol.StatusWidget{Items: []protocol.StatusItem{{Name: "api", State: "up", Detail: "ok"}}}},
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "ping"}},
		}}, nil
	}
	return m, st
}

func TestOldPluginGoldens(t *testing.T) {
	for _, api := range []string{"^1.3", "^1.4"} {
		m, _ := legacyPlugin("legacy", api)
		e := newPluginEnv(t, m)
		id := "legacy"
		for name, target := range map[string]string{
			"nav":    "/plugins/slot?slot=nav.page&plugin=" + id + "&slot_id=main",
			"drawer": "/plugins/slot?slot=container.action&plugin=" + id + "&slot_id=restart&container=web",
			"panel":  "/plugins/slot?slot=dashboard.panel&plugin=" + id + "&slot_id=panel",
		} {
			rr := e.as(RoleAdmin).hx("GET", target, nil)
			if rr.Code != 200 {
				t.Fatalf("%s %s: %d", api, name, rr.Code)
			}
			got := volatileRE.ReplaceAllString(rr.Body.String(), "${1}X")
			path := filepath.Join("testdata", "compat", api[1:]+"-"+name+".html")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s %s differs from %s:\n%s", api, name, path, got)
			}
		}
	}
}
