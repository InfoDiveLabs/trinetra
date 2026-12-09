package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermMetricsRead, manifest.PermAlertsRaise, manifest.PermMetricsPublish}

func TestManifestValid(t *testing.T) {
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.CheckWith(dir, checksCatalog(t)); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "slo" {
		t.Fatalf("id = %q", m.ID)
	}
	want := map[manifest.Permission]bool{manifest.PermMetricsRead: true, manifest.PermAlertsRaise: true, manifest.PermMetricsPublish: true}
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
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "objectives"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{
		"objectives": json.RawMessage(`["web series=a good=\"== 1\" target=99.9 window=30d"]`),
	}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
}

func TestValidateConfig(t *testing.T) {
	cfg := func(lines string) pluginsdk.Config {
		return pluginsdk.Config{Values: map[string]json.RawMessage{"objectives": json.RawMessage(lines)}}
	}
	if errs := validateConfig(cfg(`["a series=m good=\"< 5\" target=99 window=7d", ""]`)); len(errs) != 0 {
		t.Fatalf("valid config reported %v", errs)
	}
	errs := validateConfig(cfg(`["a series=m good=\"< 5\" target=99 window=7d", "a series=m good=\"< 5\" target=99 window=7d", "b nonsense"]`))
	msg := errs["objectives"]
	for _, want := range []string{"line 2: name \"a\" already used on line 1", "line 3"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}

// points builds one-minute samples ending at now; bad(i) says whether sample i (0 = newest) is bad for "== 1".
func points(now time.Time, n int, bad func(i int) bool) []pluginsdk.SeriesPoint {
	var pts []pluginsdk.SeriesPoint
	for i := n - 1; i >= 0; i-- {
		v := 1.0
		if bad(i) {
			v = 0
		}
		pts = append(pts, pluginsdk.SeriesPoint{TS: now.Add(-time.Duration(i) * time.Minute).Unix(), Min: v, Avg: v, Max: v})
	}
	return pts
}

func hasAlert(h *pluginsdktest.FakeHost, key, sev string) bool {
	for _, a := range h.Alerts() {
		if a.Key == key && a.Severity == sev {
			return true
		}
	}
	return false
}

func hasResolved(h *pluginsdktest.FakeHost, key string) bool {
	for _, r := range h.Resolved() {
		if r.Key == key {
			return true
		}
	}
	return false
}

func TestAgainstFakeHost(t *testing.T) {
	h := pluginsdktest.New(t, "slo", perms, map[string]any{
		"objectives": []string{
			`web series=check.web.up good="== 1" target=99.9 window=30d`,
			`calm series=check.calm.up good="== 1" target=99 window=24h`,
			`ghost series=check.none.up good="== 1" target=99 window=24h`,
			`broken nonsense`,
		},
	})
	now := time.Now()
	h.SetSeries("check.web.up", points(now, 360, func(i int) bool { return i < 20 }))
	h.SetSeries("check.calm.up", points(now, 360, func(i int) bool { return false }))
	a := newApp()
	a.every = 20 * time.Millisecond
	h.Start(a.p)
	t.Cleanup(a.stop)

	waitFor(t, "fast and slow burn alerts", func() bool {
		return hasAlert(h, "slo.web.fast_burn", "critical") && hasAlert(h, "slo.web.slow_burn", "warning")
	})
	waitFor(t, "series published", func() bool {
		for _, p := range h.Published() {
			if _, ok := p.Metrics["calm.budget_remaining_pct"]; ok {
				if p.Metrics["calm.burn_1h"] != 0 {
					t.Errorf("calm burn_1h = %v", p.Metrics["calm.burn_1h"])
				}
				return true
			}
		}
		return false
	})
	for _, al := range h.Alerts() {
		if strings.HasPrefix(al.Key, "slo.calm.") || strings.HasPrefix(al.Key, "slo.ghost.") {
			t.Fatalf("unexpected alert %+v", al)
		}
	}
	for _, p := range h.Published() {
		if len(p.Metrics) > 4 {
			t.Fatalf("publish carries %d series", len(p.Metrics))
		}
		for k := range p.Metrics {
			if strings.Contains(k, "ghost") {
				t.Fatalf("published %s for an objective without data", k)
			}
		}
	}
	waitFor(t, "degraded status", func() bool {
		s := h.Status()
		return s.State == "degraded" && strings.Contains(s.Message, "line 4")
	})

	res, err := h.Render("objectives", protocol.SlotContext{})
	if err != nil || len(res.Widgets) < 2 {
		t.Fatalf("render: %v %+v", err, res)
	}
	tbl := res.Widgets[1]
	if tbl.Kind != protocol.WidgetTable || len(tbl.Table.Rows) != 3 {
		t.Fatalf("table = %+v", tbl)
	}
	last := res.Widgets[len(res.Widgets)-1]
	if last.Kind != protocol.WidgetTimeseries || last.Timeseries.Series[0].Metric != "plugin.slo.web.budget_remaining_pct" {
		t.Fatalf("chart = %+v", last)
	}

	h.SetSeries("check.web.up", points(time.Now(), 360, func(i int) bool { return false }))
	waitFor(t, "alerts resolved on recovery", func() bool {
		return hasResolved(h, "slo.web.fast_burn") && hasResolved(h, "slo.web.slow_burn")
	})

	h.SetConfig(map[string]any{"objectives": []string{}})
	waitFor(t, "empty page after objectives removed", func() bool {
		res, err := h.Render("objectives", protocol.SlotContext{})
		return err == nil && len(res.Widgets) == 1 && res.Widgets[0].Kind == protocol.WidgetText
	})
}

func TestSeriesErrorDegradesAndKeepsAlertState(t *testing.T) {
	h := pluginsdktest.New(t, "slo", perms, map[string]any{
		"objectives": []string{`web series=plugin.other.x good="== 1" target=99 window=24h`},
	})
	a := newApp()
	a.every = 20 * time.Millisecond
	h.Start(a.p)
	t.Cleanup(a.stop)
	waitFor(t, "no-data status", func() bool {
		s := h.Status()
		return s.State == "degraded" && strings.Contains(s.Message, "no data")
	})
}

func TestObjectiveLimit(t *testing.T) {
	var lines []string
	for i := 0; i < maxObjectives+1; i++ {
		lines = append(lines, `o`+string(rune('a'+i%26))+string(rune('a'+i/26))+` series=m good="< 1" target=99 window=7d`)
	}
	raw, _ := json.Marshal(lines)
	errs := validateConfig(pluginsdk.Config{Values: map[string]json.RawMessage{"objectives": raw}})
	if !strings.Contains(errs["objectives"], "at most") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestErrorStateIsShortAndMessageListed(t *testing.T) {
	o := Objective{Name: "web", Series: "cpu", Target: 99, Window: 24 * time.Hour}
	msg := "read series: permission denied for a very long reason that would not fit a cell"
	ws := ObjectivesPage([]Objective{o}, map[string]ObjState{"web": {Err: msg}}, nil)
	row := ws[0].Table.Rows[0]
	if got := row[len(row)-1]; got != "error" {
		t.Fatalf("state cell = %q", got)
	}
	found := false
	for _, w := range ws {
		if w.Kind == protocol.WidgetText && strings.Contains(w.Text.Text, msg) {
			found = true
		}
	}
	if !found {
		t.Fatalf("full error not listed: %+v", ws)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func checksCatalog(t *testing.T) capability.Catalog {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "checks@1")
	b, err := os.ReadFile("../uptime/contracts/checks@1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "0.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"default_provider":"uptime"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cat, err := regtool.DirCatalog(filepath.Dir(dir), "..")
	if err != nil {
		t.Fatal(err)
	}
	return cat
}
