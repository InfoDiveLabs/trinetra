package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermMetricsRead, manifest.PermMetricsPublish, manifest.PermAlertsRaise}

func TestManifestValid(t *testing.T) {
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.Check(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "forecast" {
		t.Fatalf("id = %q", m.ID)
	}
	want := map[manifest.Permission]bool{}
	for _, p := range perms {
		want[p] = true
	}
	if len(m.Permissions) != len(want) {
		t.Fatalf("permissions = %v", m.Permissions)
	}
	for _, p := range m.Permissions {
		if !want[p] {
			t.Fatalf("unexpected permission %q", p)
		}
	}
	for _, s := range []struct {
		slot manifest.Slot
		id   string
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "capacity"}, {manifest.SlotDashboardPanel, "overview"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	ok := map[string]json.RawMessage{"warn_days": json.RawMessage(`14`), "zfs_pools": json.RawMessage(`["tank"]`)}
	if errs := manifest.ValidateValues(m.ConfigSchema, ok); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"warn_days": json.RawMessage(`0`)}); len(errs) == 0 {
		t.Fatal("warn_days 0 should be rejected by the schema")
	}
}

func grow(now time.Time, start, perDay float64) []protocol.SeriesPoint {
	var pts []protocol.SeriesPoint
	for h := -167; h <= 0; h++ {
		v := start + float64(h)/24*perDay
		pts = append(pts, protocol.SeriesPoint{TS: now.Add(time.Duration(h) * time.Hour).Unix(), Avg: v, Min: v, Max: v})
	}
	return pts
}

func has(h *pluginsdktest.FakeHost, key, sev string) bool {
	for _, a := range h.Alerts() {
		if a.Key == key && (sev == "" || a.Severity == sev) {
			return true
		}
	}
	return false
}

func resolved(h *pluginsdktest.FakeHost, key string) bool {
	for _, r := range h.Resolved() {
		if r.Key == key {
			return true
		}
	}
	return false
}

func published(h *pluginsdktest.FakeHost, name string) (float64, bool) {
	for _, p := range h.Published() {
		if v, ok := p.Metrics[name]; ok {
			return v, true
		}
	}
	return 0, false
}

func TestAgainstFakeHost(t *testing.T) {
	now := time.Now().UTC()
	h := pluginsdktest.New(t, "forecast", perms, map[string]any{"warn_days": 14, "zfs_pools": []string{"tank", "ghost"}})
	h.SetSnapshot(protocol.DashboardView{Disks: []protocol.DiskView{{Mount: "/", UsagePct: 60}, {Mount: "/data", UsagePct: 80}, {Mount: "/var/log", UsagePct: 30}, {Mount: "/old", UsagePct: 50}}})
	h.SetSeries("disk:/", grow(now, 60, 1))
	h.SetSeries("disk:/data", grow(now, 80, 8))
	h.SetSeries("disk:/var/log", grow(now, 30, 0))
	h.SetSeries("disk:/old", grow(now, 50, -2))
	h.SetSeries("mem", grow(now, 40, 0))
	h.SetSeries("zfs:tank:cap_pct", grow(now, 70, 1.5))

	a := newApp()
	a.now = func() time.Time { return now }
	h.Start(a.p)
	a.evaluate()

	if v, ok := published(h, "disk.root.days_to_full"); !ok || v < 39 || v > 41 {
		t.Fatalf("disk.root.days_to_full = %v %v", v, ok)
	}
	if v, ok := published(h, "zfs.tank.days_to_full"); !ok || v < 19 || v > 21 {
		t.Fatalf("zfs.tank.days_to_full = %v %v", v, ok)
	}
	for _, name := range []string{"disk.var_log.days_to_full", "disk.old.days_to_full", "mem.days_to_full", "zfs.ghost.days_to_full"} {
		if _, ok := published(h, name); ok {
			t.Errorf("%s published for a steady or missing series", name)
		}
	}
	for _, p := range h.Published() {
		for name := range p.Metrics {
			if !manifest.MetricPattern.MatchString(name) {
				t.Errorf("invalid metric name %q", name)
			}
		}
	}
	if !has(h, "disk.data.filling", "critical") {
		t.Fatalf("alerts = %+v", h.Alerts())
	}
	for _, key := range []string{"disk.root.filling", "disk.var_log.filling", "disk.old.filling", "mem.filling", "zfs.tank.filling"} {
		if has(h, key, "") {
			t.Errorf("unexpected alert %s", key)
		}
	}
	if st := h.Status(); st.State != "ok" {
		t.Fatalf("status = %+v", st)
	}

	a.evaluate()
	n := 0
	for _, al := range h.Alerts() {
		if al.Key == "disk.data.filling" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("critical alert raised %d times", n)
	}

	h.SetSeries("disk:/", grow(now, 60, 5))
	a.evaluate()
	if !has(h, "disk.root.filling", "warning") {
		t.Fatalf("alerts = %+v", h.Alerts())
	}

	h.SetSeries("disk:/data", grow(now, 80, 0))
	a.evaluate()
	if !resolved(h, "disk.data.filling") {
		t.Fatalf("resolved = %+v", h.Resolved())
	}

	h.SetSnapshot(protocol.DashboardView{Disks: []protocol.DiskView{{Mount: "/data", UsagePct: 80}}})
	a.evaluate()
	if !resolved(h, "disk.root.filling") {
		t.Fatalf("a removed mount keeps its alert: %+v", h.Resolved())
	}

	res, err := h.Render("capacity", protocol.SlotContext{})
	if err != nil || len(res.Widgets) == 0 || res.Widgets[len(res.Widgets)-1].Kind != protocol.WidgetTable {
		t.Fatalf("render: %v %+v", err, res)
	}
	tbl := res.Widgets[len(res.Widgets)-1].Table
	for _, row := range tbl.Rows {
		if len(row) != len(tbl.Columns) {
			t.Fatalf("row %v has %d cells for %d columns", row, len(row), len(tbl.Columns))
		}
	}
	if _, err := h.Render("overview", protocol.SlotContext{}); err != nil {
		t.Fatal(err)
	}
}

func TestWarnDaysSetting(t *testing.T) {
	now := time.Now().UTC()
	h := pluginsdktest.New(t, "forecast", perms, map[string]any{"warn_days": 5})
	h.SetSnapshot(protocol.DashboardView{Disks: []protocol.DiskView{{Mount: "/", UsagePct: 60}}})
	h.SetSeries("disk:/", grow(now, 60, 3))
	a := newApp()
	a.now = func() time.Time { return now }
	h.Start(a.p)
	a.evaluate()
	if has(h, "disk.root.filling", "") {
		t.Fatal("13 days to full alerted with warn_days=5")
	}
	h.SetConfig(map[string]any{"warn_days": 20})
	deadline := time.Now().Add(3 * time.Second)
	for !has(h, "disk.root.filling", "warning") {
		if time.Now().After(deadline) {
			t.Fatalf("no warning after warn_days raised: %+v", h.Alerts())
		}
		a.evaluate()
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInsufficientAndStaleHistoryRaisesNothing(t *testing.T) {
	now := time.Now().UTC()
	h := pluginsdktest.New(t, "forecast", perms, nil)
	h.SetSnapshot(protocol.DashboardView{Disks: []protocol.DiskView{{Mount: "/", UsagePct: 99}}})
	h.SetSeries("disk:/", grow(now, 99, 5)[150:])
	a := newApp()
	a.now = func() time.Time { return now }
	h.Start(a.p)
	a.evaluate()
	if len(h.Alerts()) != 0 {
		t.Fatalf("alerts = %+v", h.Alerts())
	}
}

func TestSeriesCap(t *testing.T) {
	now := time.Now().UTC()
	h := pluginsdktest.New(t, "forecast", perms, nil)
	var disks []protocol.DiskView
	for i := 0; i < 300; i++ {
		m := "/m" + strconv.Itoa(i)
		disks = append(disks, protocol.DiskView{Mount: m, UsagePct: 50})
		h.SetSeries("disk:"+m, grow(now, 50, 1))
	}
	h.SetSnapshot(protocol.DashboardView{Disks: disks})
	h.SetSeriesCap(200)
	a := newApp()
	a.now = func() time.Time { return now }
	h.Start(a.p)
	a.evaluate()
	names := map[string]bool{}
	for _, p := range h.Published() {
		for n := range p.Metrics {
			names[n] = true
		}
	}
	if len(names) > maxResources || len(names) == 0 {
		t.Fatalf("published %d series", len(names))
	}
	if st := h.Status(); st.State != "degraded" || !strings.Contains(st.Message, "not forecast") {
		t.Fatalf("status = %+v", st)
	}
}
