package web

import (
	"os"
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

func TestTableRefreshSwapsInPlace(t *testing.T) {
	js := readAsset(t, "app.js")
	i := strings.Index(js, "function swTableRefresh")
	j := strings.Index(js[i:], "\n  }\n")
	body := js[i : i+j]
	if strings.Contains(body, "location.reload") || !strings.Contains(body, "replaceWith(") || strings.Count(body, "fetch(") != 1 || !strings.Contains(body, "swColdTries=0") {
		t.Errorf("the refresh must swap the table in place and reset the cold counter:\n%s", body)
	}
	if !strings.Contains(body, "dispatchEvent(new Event('input'") {
		t.Errorf("the filter must be re-applied after the swap")
	}
}

func TestTableRefreshRebuildsTheOpenDrawer(t *testing.T) {
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "function swRefreshDrawer") || !strings.Contains(js, "swRefreshDrawer()") || !strings.Contains(js, "drawer.setAttribute('data-src',url)") {
		t.Errorf("an open drawer must be rebuilt from the refreshed row or re-fetched")
	}
}

func TestErrorsTableHasAnID(t *testing.T) {
	b, err := os.ReadFile("templates/errors.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `<table id="err-groups" class="cards err-groups"`) {
		t.Errorf("the errors table needs an id to be swapped in place")
	}
}

func TestDrawerPluginButtonsMatchCoreButtons(t *testing.T) {
	css := readAsset(t, "style.css")
	if !strings.Contains(css, ":is(.drawer-actions,.err-actions) .btn.pw-open{padding-top:9px; padding-bottom:9px; font-size:13px; line-height:15px}") {
		t.Errorf("plugin buttons in the drawer must match the core buttons beside them")
	}
}

func TestDashboardStatRowChoosesColumnsFromTheCount(t *testing.T) {
	css := readAsset(t, "style.css")
	for _, want := range []string{
		".g-stat{grid-template-columns:repeat(4,1fr)}",
		".g-stat:has(>:nth-child(5):last-child){grid-template-columns:repeat(5,1fr)}",
		".g-stat:has(>:nth-child(6):last-child){grid-template-columns:repeat(3,1fr)}",
		".g-stat:has(>:nth-child(7):last-child)>:last-child{grid-column:span 2}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	b, err := os.ReadFile("templates/dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `<div class="grid g-stat">`) {
		t.Errorf("the stat row must use g-stat")
	}
}

func TestRowActionsColumnIsSticky(t *testing.T) {
	css := readAsset(t, "style.css")
	for _, want := range []string{
		"table[data-rowcells] :is(th.rh-actions, td.card-actions){position:sticky; right:0; background:var(--surface); box-shadow:inset 1px 0 0 var(--border-soft)}",
		"table[data-rowcells] tbody tr:hover>td.card-actions{background:linear-gradient(var(--surface2),var(--surface2)) var(--surface)}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}

func TestPendingConsentBadgeShowsTheUpdatesTrust(t *testing.T) {
	st := capConsumer()
	st.Trust = plugin.TrustVerified
	st.Pending = &plugin.PendingUpdate{Version: "3.0.0", Manifest: manifest.Manifest{ID: "digest", Name: "Digest", Version: "3.0.0"}, Trust: plugin.TrustUnverified}
	e := newPluginEnv(t, newFakeManager(st))
	body := e.get(RoleAdmin, "/integrations/digest/enable?pending=1").Body.String()
	head := body[strings.Index(body, `<div class="head">`):]
	head = head[:strings.Index(head, "</div>")]
	if strings.Contains(head, "Verified") || !strings.Contains(head, "Unverified") {
		t.Errorf("a pending update's badge must show the update's trust, got %s", head)
	}
	plain := e.get(RoleAdmin, "/integrations/digest/enable").Body.String()
	hi := strings.Index(plain, `<div class="head">`)
	if hi < 0 || !strings.Contains(plain[hi:hi+300], ">Verified</span>") {
		t.Errorf("the installed version's consent keeps its own badge")
	}
}

func TestPluginCellsWrapBeforeActionsClip(t *testing.T) {
	css := readAsset(t, "style.css")
	if !strings.Contains(css, `table.cards td[id^="rc-"]{white-space:normal; overflow-wrap:anywhere}`) {
		t.Errorf("plugin cells must wrap so the actions column stays in view")
	}
	if !strings.Contains(css, "table[data-rowcells] .meter{min-width:100px}") {
		t.Errorf("meters in a table with plugin columns must be allowed to shrink")
	}
}

func TestDrawerObserverDisconnectsWithItsLogBox(t *testing.T) {
	js := readAsset(t, "app.js")
	if !strings.Contains(js, "obs.disconnect()") {
		t.Errorf("every drawer rebuild leaks a MutationObserver on #swDrawer")
	}
}

func TestIdentityColumnsStickAndNamesWrapByWord(t *testing.T) {
	css := readAsset(t, "style.css")
	for _, want := range []string{
		"table[data-rowcells] td.card-title{overflow-wrap:break-word; min-width:18ch; max-width:34ch}",
		":is(#tbl-containers,#tbl-services)[data-rowcells]:not(:has(th.pick)) :is(thead th:nth-child(1), td[data-label=State]){position:sticky; left:0;",
		":is(#tbl-containers,#tbl-services)[data-rowcells]:not(:has(th.pick)) :is(thead th:nth-child(2), td.card-title){position:sticky; left:var(--rh-id1,136px);",
		":is(#tbl-containers,#tbl-services)[data-rowcells] tbody tr:hover>:is(td[data-label=State],td.card-title){background:",
		"table[data-rowcells] .cell-group[data-clip]{display:-webkit-box; -webkit-line-clamp:2; -webkit-box-orient:vertical; overflow:hidden}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	rh, _ := os.ReadFile("templates/plugin_rowhooks.html")
	if !strings.Contains(string(rh), `<div class="cell-group" data-clip{{with .Cell.Text}} title="{{.}}"{{end}}>`) {
		t.Errorf("a wrapped plugin cell keeps its full text reachable")
	}
}
