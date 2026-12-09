package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var fleetPerms = append(append([]manifest.Permission(nil), perms...), manifest.PermMetricsRead, manifest.PermFleetRead)

type locEnv struct {
	t   *testing.T
	h   *pluginsdktest.FakeHost
	a   *app
	now time.Time
}

func newLocEnv(t *testing.T, granted []manifest.Permission, nodes []string, checks ...string) *locEnv {
	t.Helper()
	h := pluginsdktest.New(t, "uptime", granted, map[string]any{"checks": checks, "default_interval": "1h"})
	a := newApp(&Prober{})
	a.sched.jitter = func(time.Duration) time.Duration { return time.Hour }
	e := &locEnv{t: t, h: h, a: a, now: time.Unix(1_800_000_000, 0)}
	a.now = func() time.Time { return e.now }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	waitFor(t, "config applied", func() bool { cs, _ := a.store.Snapshot(); return len(cs) == len(checks) })
	var ns []protocol.NodeSummary
	for i, n := range nodes {
		ns = append(ns, protocol.NodeSummary{ID: n, Name: n, Self: i == 0, State: "online"})
	}
	h.SetFleetNodes(ns)
	return e
}

func (e *locEnv) point(node, check string, v float64, age time.Duration) {
	e.t.Helper()
	pts := []protocol.SeriesPoint{{TS: e.now.Add(-age).Unix(), Min: v, Avg: v, Max: v}}
	metric := "plugin.uptime.check." + check + ".up"
	if node == "n0" {
		e.h.SetSeries(metric, pts)
		return
	}
	e.h.SetNodeSeries(node, metric, pts)
}

func (e *locEnv) raised(key string) int {
	n := 0
	for _, al := range e.h.Alerts() {
		if al.Key == key && al.Severity == "critical" {
			n++
		}
	}
	return n
}

func (e *locEnv) resolved(key string) int {
	n := 0
	for _, r := range e.h.Resolved() {
		if r.Key == key {
			n++
		}
	}
	return n
}

func (e *locEnv) table() ([]string, [][]string) {
	e.t.Helper()
	res, err := e.h.Render("checks", protocol.SlotContext{})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, w := range res.Widgets {
		if w.Kind == protocol.WidgetTable && w.Title == "By location" {
			return w.Table.Columns, w.Table.Rows
		}
	}
	return nil, nil
}

func nodeNames(n int) []string {
	out := []string{"n0"}
	for i := 1; i < n; i++ {
		out = append(out, fmt.Sprintf("n%02d", i))
	}
	return out
}

const everywhere = "check.web.down_everywhere"

func TestLocationsAllUp(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1", "n2"}, "tcp a.test:1 name=web")
	for _, n := range []string{"n0", "n1", "n2"} {
		e.point(n, "web", 1, time.Minute)
	}
	e.a.refreshLocations()
	cols, rows := e.table()
	if strings.Join(cols, ",") != "Check,n0,n1,n2" || len(rows) != 1 || strings.Join(rows[0], ",") != "web,up,up,up" {
		t.Fatalf("table = %v %v", cols, rows)
	}
	if e.raised(everywhere) != 0 {
		t.Fatal("alert raised with all up")
	}
}

func TestLocationsOneDownNoEverywhereAlert(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1", "n2"}, "tcp a.test:1 name=web")
	e.point("n0", "web", 1, time.Minute)
	e.point("n1", "web", 0, time.Minute)
	e.point("n2", "web", 1, time.Minute)
	e.a.refreshLocations()
	_, rows := e.table()
	if strings.Join(rows[0], ",") != "web,up,down,up" {
		t.Fatalf("rows = %v", rows)
	}
	if e.raised(everywhere) != 0 {
		t.Fatal("alert raised with one location up")
	}
}

func TestLocationsAlertLifecycle(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1", "n2"}, "tcp a.test:1 name=web")
	for _, n := range []string{"n0", "n1", "n2"} {
		e.point(n, "web", 0, time.Minute)
	}
	e.a.refreshLocations()
	waitFor(t, "raised", func() bool { return e.raised(everywhere) == 1 })
	e.a.refreshLocations()
	if e.raised(everywhere) != 1 {
		t.Fatalf("raised %d times, want once", e.raised(everywhere))
	}
	e.point("n1", "web", 1, time.Minute)
	e.a.refreshLocations()
	waitFor(t, "resolved", func() bool { return e.resolved(everywhere) == 1 })
}

func TestLocationsEverywhereResolvedWhenCheckRemoved(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1"}, "tcp a.test:1 name=web")
	e.point("n0", "web", 0, time.Minute)
	e.point("n1", "web", 0, time.Minute)
	e.a.refreshLocations()
	waitFor(t, "raised", func() bool { return e.raised(everywhere) == 1 })
	e.h.SetConfig(map[string]any{"checks": []string{"tcp b.test:1 name=other"}, "default_interval": "1h"})
	waitFor(t, "resolved on removal", func() bool { return e.resolved(everywhere) == 1 })
	e.a.refreshLocations()
	if e.raised(everywhere) != 1 {
		t.Fatal("removed check re-raised")
	}
}

func TestLocationsUnknownCells(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1", "n2", "n3"}, "tcp a.test:1 name=web", "tcp b.test:1 name=db")
	e.point("n0", "web", 1, time.Minute)
	e.point("n1", "web", 0, time.Hour)
	e.point("n0", "db", 0, time.Minute)
	e.point("n2", "db", 0, time.Minute)
	e.a.refreshLocations()
	cols, rows := e.table()
	if strings.Join(cols, ",") != "Check,n0,n2" {
		t.Fatalf("cols = %v (nodes with no recent points must not be columns)", cols)
	}
	if strings.Join(rows[0], ",") != "web,up,unknown" || strings.Join(rows[1], ",") != "db,down,down" {
		t.Fatalf("rows = %v", rows)
	}
	waitFor(t, "db everywhere", func() bool { return e.raised("check.db.down_everywhere") == 1 })
	if e.raised(everywhere) != 0 {
		t.Fatal("web raised everywhere with one up and rest unknown")
	}
}

func TestLocationsNeedTwoReportingToAlert(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1"}, "tcp a.test:1 name=web")
	e.point("n0", "web", 0, time.Minute)
	e.a.refreshLocations()
	if e.raised(everywhere) != 0 {
		t.Fatal("alert raised with one reporting location")
	}
	if cols, _ := e.table(); cols != nil {
		t.Fatalf("table shown with one location: %v", cols)
	}
}

func TestLocationsNonMaster(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0"}, "tcp a.test:1 name=web")
	e.point("n0", "web", 0, time.Minute)
	e.a.refreshLocations()
	if cols, _ := e.table(); cols != nil {
		t.Fatalf("table on non-master: %v", cols)
	}
	if e.raised(everywhere) != 0 || e.h.Status().State == "degraded" {
		t.Fatalf("non-master raised alert or degraded: %+v", e.h.Status())
	}
}

func TestLocationsWithoutFleetPermission(t *testing.T) {
	e := newLocEnv(t, perms, []string{"n0", "n1", "n2"}, "tcp a.test:1 name=web")
	for _, n := range []string{"n0", "n1", "n2"} {
		e.point(n, "web", 0, time.Minute)
	}
	e.a.refreshLocations()
	if cols, _ := e.table(); cols != nil {
		t.Fatalf("table without permission: %v", cols)
	}
	if e.raised(everywhere) != 0 {
		t.Fatal("alert raised without fleet.read")
	}
	if st := e.h.Status(); st.State == "degraded" || st.State == "error" {
		t.Fatalf("status = %+v", st)
	}
}

func TestLocationsFleetLostResolvesAlert(t *testing.T) {
	e := newLocEnv(t, fleetPerms, []string{"n0", "n1"}, "tcp a.test:1 name=web")
	e.point("n0", "web", 0, time.Minute)
	e.point("n1", "web", 0, time.Minute)
	e.a.refreshLocations()
	waitFor(t, "raised", func() bool { return e.raised(everywhere) == 1 })
	e.h.SetFleetNodes([]protocol.NodeSummary{{ID: "n0", Name: "n0", Self: true}})
	e.a.refreshLocations()
	waitFor(t, "resolved", func() bool { return e.resolved(everywhere) == 1 })
	if cols, _ := e.table(); cols != nil {
		t.Fatal("table still shown")
	}
}

func TestLocationsNodeCap(t *testing.T) {
	e := newLocEnv(t, fleetPerms, nodeNames(80), "tcp a.test:1 name=web")
	for _, n := range nodeNames(80) {
		e.point(n, "web", 1, time.Minute)
	}
	e.a.refreshLocations()
	nodes, _ := e.a.locations.snapshot(e.now)
	if len(nodes) != maxLocationNodes {
		t.Fatalf("%d nodes tracked, want %d", len(nodes), maxLocationNodes)
	}
}

func TestLocationReadsPerCycleCapped(t *testing.T) {
	var checks []string
	for i := 0; i < 40; i++ {
		checks = append(checks, fmt.Sprintf("tcp a.test:%d name=c%02d", i+1, i))
	}
	e := newLocEnv(t, fleetPerms, nodeNames(50), checks...)
	e.a.refreshLocations()
	if n := e.a.locations.lastReads(); n == 0 || n > locationReadsPerCycle {
		t.Fatalf("%d reads in one cycle, cap %d", n, locationReadsPerCycle)
	}
}

func TestLocationTablesSplitWideFleets(t *testing.T) {
	var nodes []locNode
	cells := map[string]map[string]string{"web": {}}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("n%02d", i)
		nodes = append(nodes, locNode{ID: id, Name: id})
		cells["web"][id] = locUp
	}
	ws := LocationTables([]Check{{Name: "web"}}, nodes, cells)
	if len(ws) != 3 {
		t.Fatalf("%d tables for 25 nodes, want 3", len(ws))
	}
	for _, w := range ws {
		if len(w.Table.Columns) > pluginsdk.MaxTableColumns {
			t.Fatalf("%d columns", len(w.Table.Columns))
		}
	}
}

func TestCellFor(t *testing.T) {
	now := time.Unix(1000, 0)
	if got := cellFor(nil, errors.New("offline"), now, time.Minute); got != locUnknown {
		t.Fatalf("cell on error = %s", got)
	}
	if got := cellFor(nil, nil, now, time.Minute); got != locUnknown {
		t.Fatalf("cell on no points = %s", got)
	}
	old := []protocol.SeriesPoint{{TS: now.Add(-time.Hour).Unix(), Avg: 1}}
	if got := cellFor(old, nil, now, time.Minute); got != locUnknown {
		t.Fatalf("cell on old points = %s", got)
	}
	mixed := []protocol.SeriesPoint{{TS: now.Add(-2 * time.Minute).Unix(), Avg: 1}, {TS: now.Add(-time.Minute).Unix(), Avg: 0}}
	if got := cellFor(mixed, nil, now, 10*time.Minute); got != locDown {
		t.Fatalf("latest point must decide, got %s", got)
	}
}
