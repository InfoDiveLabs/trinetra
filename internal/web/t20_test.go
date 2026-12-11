package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestRowCellsColdRereadSignalsCold(t *testing.T) {
	m, _ := containersPlugin()
	cold := true
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		if r.Object == "container" {
			c := map[string]protocol.Cell{"web": {Text: "9"}}
			if cold {
				c = nil
			}
			return plugin.RowHooksResult{Columns: []plugin.RowColumn{columnPlugin(c, false)}}, nil
		}
		return plugin.RowHooksResult{}, nil
	}
	e := monitoringHookEnv(t, m, m)
	rr := e.get(RoleAdmin, "/plugins/rowcells?object=container")
	if rr.Header().Get("HX-Trigger") != "rowcells-cold" {
		t.Errorf("a re-read that is still cold must say so, got %q", rr.Header().Get("HX-Trigger"))
	}
	cold = false
	rr = e.get(RoleAdmin, "/plugins/rowcells?object=container")
	if rr.Header().Get("HX-Trigger") != "" {
		t.Errorf("a warm re-read must not ask again, got %q", rr.Header().Get("HX-Trigger"))
	}
}

func TestAppJSRefreshesTableAfterAction(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"rowcells-cold", "swTableRefresh"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
	i := strings.Index(js, "dlg.addEventListener('close'")
	if i < 0 || !strings.Contains(js[i:i+400], "swTableRefresh") {
		t.Errorf("closing the dialog after an action must refresh the table")
	}
}

func TestRowCellsRetryIsBounded(t *testing.T) {
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "swColdTries") || !strings.Contains(js, "<2") {
		t.Errorf("cold re-reads must stop after 2 extra tries")
	}
}

func TestGroupedCardsTableKeepsFrameAt390(t *testing.T) {
	css := readAsset(t, "style.css")
	if !strings.Contains(css, ".plugin-widget:not(.pw-group):has(.plugin-table-wrap>table.cards)") {
		t.Errorf("a grouped widget must keep its frame when one member is a cards table")
	}
	if strings.Contains(css, "\n  .plugin-widget:has(.plugin-table-wrap>table.cards)") {
		t.Errorf("the frame-dropping rule still matches groups")
	}
}

func TestSectionPlaceholdersCarryTheirLabel(t *testing.T) {
	m := newFakeManager(demoStatus())
	pnl := offer("demo", manifest.SlotDashboardPanel, "p", manifest.RoleViewer)
	hs := offer("demo", manifest.SlotHostSection, "hs", manifest.RoleViewer)
	cs := offer("demo", manifest.SlotContainerSection, "cs", manifest.RoleViewer)
	cs.Title = "Resource <watch>"
	ca := offer("demo", manifest.SlotContainerAction, "ca", manifest.RoleViewer)
	ca.Title = "ActionTitle"
	m.offers = []plugin.SlotOffer{pnl, hs, cs, ca}
	e := newPluginEnv(t, m)
	e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"demo/p"}})

	dash := e.get(RoleViewer, "/").Body.String()
	if !regexp.MustCompile(`class="plugin-panel" hx-get[^>]*><div class="plugin-panel-head"><span class="eyebrow">Title p</span><span class="note">Plugin demo</span></div>`).MatchString(dash) {
		t.Errorf("dashboard placeholder lacks its panel head")
	}
	host := e.get(RoleViewer, "/host").Body.String()
	if !regexp.MustCompile(`class="plugin-section" hx-get[^>]*><div class="section-label"><span class="eyebrow">Title hs</span></div>`).MatchString(host) {
		t.Errorf("host placeholder lacks its section label")
	}
	body := e.get(RoleViewer, "/plugins/slot?slot=container.section&container=web").Body.String()
	if !strings.Contains(body, `<div class="section-label"><span class="eyebrow">Resource &lt;watch&gt;</span></div>`) {
		t.Errorf("container section placeholder lacks its label: %s", body)
	}
	body = e.get(RoleViewer, "/plugins/slot?slot=container.action&container=web").Body.String()
	if strings.Contains(body, "ActionTitle") || strings.Contains(body, "section-label") {
		t.Errorf("an action placeholder must not carry a heading: %s", body)
	}
}

func TestLongCardTitleWrapsOnDesktop(t *testing.T) {
	css := readAsset(t, "style.css")
	if !strings.Contains(css, "table.cards td.card-title{overflow-wrap:anywhere}") {
		t.Errorf("an unbreakable container name pushes the row actions out of the table")
	}
}

func TestDisabledPluginButtonMatchesEnabledSize(t *testing.T) {
	css := readAsset(t, "style.css")
	if !strings.Contains(css, ".btn.pw-open{padding-top:4px; padding-bottom:4px; font-size:12.5px; font-family:inherit; line-height:inherit}") {
		t.Errorf("a disabled plugin button must take the font and line height an enabled link gets")
	}
}

func TestExpiredSessionDialogSaysSo(t *testing.T) {
	js := readAsset(t, "app.js")
	i := strings.Index(js, "Cannot open this action")
	if i < 0 || !strings.Contains(js[i-400:i+500], "Session expired") || !strings.Contains(js[i-400:i+500], "responseURL") {
		t.Errorf("a login redirect inside the action dialog must say the session expired, not that Trinetra answered 200")
	}
}
