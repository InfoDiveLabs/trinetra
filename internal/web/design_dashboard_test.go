package web

import (
	"fmt"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func sixteenAlerts() []protocol.AlertRecord {
	var recs []protocol.AlertRecord
	for i := 0; i < 16; i++ {
		recs = append(recs, protocol.AlertRecord{
			Key: fmt.Sprintf("plugin.uptime.check.c%d.down", i), Title: fmt.Sprintf("c%d is down", i),
			Severity: "critical", Source: "plugin:uptime", Time: int64(1700000000 + i),
		})
	}
	return recs
}

func alertsEnv(t *testing.T, recs []protocol.AlertRecord) *pluginEnv {
	t.Helper()
	up := demoStatus()
	up.ID, up.Manifest.ID, up.Manifest.Name = "uptime", "uptime", "Uptime"
	e := newPluginEnv(t, newFakeManager(up))
	e.d.API = fakeAPI{snap: dashboardTestView(), active: recs}
	e.h = newHandler(e.d)
	return e
}

func TestDashboardCapsActiveAlertsAtSix(t *testing.T) {
	body := alertsEnv(t, sixteenAlerts()).get(RoleAdmin, "/").Body.String()
	i := strings.Index(body, "Active alerts")
	j := strings.Index(body[i:], "Top containers")
	panel := body[i : i+j]
	if n := strings.Count(panel, `<div class="row">`); n != 6 {
		t.Errorf("active alert rows = %d, want 6", n)
	}
	if !strings.Contains(panel, `href="/alerts"`) || !strings.Contains(panel, "View all 16 alerts") {
		t.Errorf("no View all 16 alerts link: %s", panel)
	}
}

func TestDashboardFewAlertsHaveNoViewAll(t *testing.T) {
	body := alertsEnv(t, sixteenAlerts()[:3]).get(RoleAdmin, "/").Body.String()
	if strings.Contains(body, "View all") {
		t.Error("View all link with only 3 alerts")
	}
}

func TestAlertSubtitleNamesThePluginNotItsKey(t *testing.T) {
	e := alertsEnv(t, sixteenAlerts()[:2])
	dash := e.get(RoleAdmin, "/").Body.String()
	if !strings.Contains(dash, "from Uptime") {
		t.Errorf("dashboard does not say where the alert is from")
	}
	if strings.Contains(dash, `<span class="mono">plugin.uptime`) || strings.Contains(dash, "plugin:uptime") {
		t.Error("dashboard shows the raw plugin key or source")
	}
	page := e.get(RoleAdmin, "/alerts").Body.String()
	if !strings.Contains(page, "from Uptime") || strings.Contains(page, `<span class="mono">plugin.uptime`) || strings.Contains(page, ">plugin:uptime<") {
		t.Error("alerts page shows the raw plugin key or source")
	}
}

func TestCoreAlertSubtitleKeepsItsReason(t *testing.T) {
	recs := []protocol.AlertRecord{{Key: "disk:/", Severity: "critical", Source: "disk:/ = 91.0 >= threshold 90.0", Time: 1700000000}}
	body := alertsEnv(t, recs).get(RoleAdmin, "/").Body.String()
	if !strings.Contains(body, "disk:/ = 91.0 &gt;= threshold 90.0") {
		t.Error("a core alert lost its reason")
	}
}

var sevCellRE = regexp.MustCompile(`(?s)<td data-label="Severity">(.*?)</td>`)

func TestFiringSeverityShowsSeverityAndSortsCriticalFirst(t *testing.T) {
	recs := []protocol.AlertRecord{
		{Key: "w1", Title: "warn old", Severity: "warning", Source: "x", Time: 1700000000},
		{Key: "c1", Title: "crit new", Severity: "critical", Source: "x", Time: 1700000500},
		{Key: "c0", Title: "crit old", Severity: "critical", Source: "x", Time: 1700000100},
	}
	body := alertsEnv(t, recs).get(RoleAdmin, "/alerts").Body.String()
	cells := sevCellRE.FindAllStringSubmatch(body, -1)
	if len(cells) < 3 {
		t.Fatalf("severity cells = %d", len(cells))
	}
	if strings.Contains(cells[0][1], ">active<") {
		t.Error("severity column still says active")
	}
	if !strings.Contains(cells[0][1], "critical") || !strings.Contains(cells[2][1], "warning") {
		t.Errorf("order/labels wrong: %q ... %q", cells[0][1], cells[2][1])
	}
	if strings.Index(body, "crit old") > strings.Index(body, "crit new") {
		t.Error("within a severity the oldest alert should come first")
	}
}

func TestZeroCountTilesAreNotToned(t *testing.T) {
	body := alertsEnv(t, nil).get(RoleAdmin, "/alerts").Body.String()
	if strings.Contains(body, `<div class="count bad"><div class="n">0</div>`) || strings.Contains(body, `<div class="count warnc"><div class="n">0</div>`) {
		t.Error("a zero count is toned as a problem")
	}
}

func TestDiskTrendWithoutHistoryIsADashWithAReason(t *testing.T) {
	if got := diskTrendText(0, false); got != "–" {
		t.Errorf("diskTrendText(unknown) = %q, want a dash, not a claim of stability", got)
	}
	e := alertsEnv(t, nil)
	v := dashboardTestView()
	for i := range v.Disks {
		v.Disks[i].DaysToFullKnown = false
	}
	e.d.API = fakeAPI{snap: v}
	e.h = newHandler(e.d)
	body := e.get(RoleAdmin, "/").Body.String()
	if !strings.Contains(body, `title="Needs 48 h of history"`) {
		t.Error("the trend cell does not say why it is empty")
	}
}

func TestPanelPickerSplitsTilesFromPanelsAndMutesThePluginName(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{
		offer("p", manifest.SlotDashboardPanel, "pan", manifest.RoleViewer),
		offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer),
	}
	m.offers[0].Title, m.offers[1].Title = "Capacity forecast", "Checks down"
	m.offers[0].PluginName, m.offers[1].PluginName = "Forecast", "Uptime"
	page := newPluginEnv(t, m).get(RoleViewer, "/dashboard/panels").Body.String()
	tiles, panels := strings.Index(page, ">Tiles<"), strings.Index(page, ">Panels<")
	if tiles < 0 || panels < tiles {
		t.Fatalf("want a Tiles group before a Panels group: %d %d", tiles, panels)
	}
	if i := strings.Index(page, "Checks down"); i < tiles || i > panels {
		t.Error("the stat tile is not under Tiles")
	}
	if i := strings.Index(page, "Capacity forecast"); i < panels {
		t.Error("the panel is not under Panels")
	}
	if strings.Contains(page, "(stat tile)") {
		t.Error("the picker still tags tiles in the title")
	}
	if !strings.Contains(page, `<span class="note">· Forecast</span>`) {
		t.Error("the plugin name is not muted beside the title")
	}
}

func TestMonitoringRowShowsWhyAStartIsRefused(t *testing.T) {
	st := hookStatus("containers", "Container control", "start", "stop")
	for i, v := range []string{"start", "stop"} {
		st.Manifest.Contributes.Actions[i].Permission = manifest.PermDockerControl
		st.Manifest.Contributes.Actions[i].Verb = v
	}
	st.Granted = []manifest.Permission{manifest.PermDockerControl}
	m := newFakeManager(st)
	m.hooksFn = func(plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		a := hookAction("containers", "Container control", "start", "Start")
		a.Ticketed = true
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"fresh": {a}, "web": {a}}}, nil
	}
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{Reason: neverStartedReason, NeverStarted: true}, nil
	}
	d := monitoringTestDeps(t)
	v := monitoringTestView()
	v.Containers = []MonitoringContainerView{{Name: "web", State: "exited"}, {Name: "fresh", State: "created"}}
	d.API = fakeAPI{monitoring: v}
	d.Plugins = func() plugin.Manager { return m }
	e := &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
	body := e.get(RoleAdmin, "/monitoring").Body.String()
	if n := strings.Count(body, `<button type="button" class="btn ghost pw-open" disabled`); n != 1 {
		t.Fatalf("disabled Start buttons = %d, want 1 (the created row only)", n)
	}
	if !strings.Contains(body, "Never started. Start it once with Docker first.") {
		t.Error("the refused row does not say why next to the button")
	}
	if len(m.refusalReqs) != 1 || m.refusalReqs[0].Container != "fresh" {
		t.Errorf("refusal requests = %+v, want one for the created container", m.refusalReqs)
	}
}

func TestDashboardWarningAlertLEDIsNotCritical(t *testing.T) {
	recs := sixteenAlerts()[:1]
	recs[0].Severity = "warning"
	body := alertsEnv(t, recs).get(RoleAdmin, "/").Body.String()
	i := strings.Index(body, "Active alerts")
	panel := body[i : i+strings.Index(body[i:], "Top containers")]
	if !strings.Contains(panel, `<span class="led warn">`) || strings.Contains(panel, `led crit`) {
		t.Errorf("warning alert LED: %s", panel)
	}
}
