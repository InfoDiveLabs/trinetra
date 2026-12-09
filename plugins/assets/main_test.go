package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermFleetRead, manifest.PermAlertsRaise}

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
	if m.ID != "assets" {
		t.Fatalf("id = %q", m.ID)
	}
	want := map[manifest.Permission]bool{manifest.PermFleetRead: true, manifest.PermAlertsRaise: true}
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
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotAlertRules, "rules"}, {manifest.SlotNavPage, "assets"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{
		"items": json.RawMessage(`["web cost=5EUR/month renews=2027-01-01"]`), "warn_days": json.RawMessage(`30`),
	}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
}

func TestValidateConfig(t *testing.T) {
	cfg := func(lines string) pluginsdk.Config {
		return pluginsdk.Config{Values: map[string]json.RawMessage{"items": json.RawMessage(lines)}}
	}
	if errs := validateConfig(cfg(`["a cost=5EUR/month", "", "b"]`)); len(errs) != 0 {
		t.Fatalf("valid config reported %v", errs)
	}
	errs := validateConfig(cfg(`["a", "A", "b cost=zzz", "web.1", "web-1"]`))
	msg := errs["items"]
	for _, want := range []string{"line 2", "already used", "line 3"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}

func TestItemLimit(t *testing.T) {
	var lines []string
	for i := 0; i < maxItems+1; i++ {
		lines = append(lines, "n"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	raw, _ := json.Marshal(lines)
	errs := validateConfig(pluginsdk.Config{Values: map[string]json.RawMessage{"items": raw}})
	if !strings.Contains(errs["items"], "at most") {
		t.Fatalf("errs = %v", errs)
	}
}

func day(offset int) string { return time.Now().UTC().AddDate(0, 0, offset).Format("2006-01-02") }

func hasAlert(h *pluginsdktest.FakeHost, key string) bool {
	for _, a := range h.Alerts() {
		if a.Key == key && a.Severity == "warning" {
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
	h := pluginsdktest.New(t, "assets", perms, map[string]any{
		"warn_days": 14,
		"items": []string{
			"alpha cost=10EUR/month renews=" + day(5) + ` provider="Hetzner" note="primary"`,
			"beta cost=120EUR/year renews=" + day(60),
			"Gamma.Local cost=$4/month renews=" + day(-2),
			"delta cost=3USD/month",
			"zzz-unlisted",
		},
	})
	h.SetFleetNodes([]pluginsdk.NodeSummary{
		{ID: "n1", Name: "alpha", Self: true, State: "online", Version: "0.6.0"},
		{ID: "n2", Name: "beta", State: "offline", Version: "0.5.0"},
		{ID: "n3", Name: "unrelated", State: "online"},
	})
	a := newApp()
	a.every = 20 * time.Millisecond
	h.Start(a.p)
	t.Cleanup(a.stop)

	waitFor(t, "due and overdue alerts", func() bool {
		return hasAlert(h, "renewal.alpha.due") && hasAlert(h, "renewal.gamma-local.due")
	})
	for _, al := range h.Alerts() {
		if al.Key == "renewal.beta.due" || al.Key == "renewal.delta.due" {
			t.Fatalf("unexpected alert %+v", al)
		}
	}
	for _, al := range h.Alerts() {
		if al.Key == "renewal.gamma-local.due" && !strings.Contains(al.Title, "overdue") {
			t.Errorf("overdue title = %q", al.Title)
		}
	}
	waitFor(t, "ok status", func() bool { return h.Status().State == "ok" })

	res, err := h.Render("assets", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 3 {
		t.Fatalf("render: %v %+v", err, res)
	}
	tbl := res.Widgets[0].Table
	if len(tbl.Rows) != 5 {
		t.Fatalf("rows = %v", tbl.Rows)
	}
	if r := tbl.Rows[0]; r[0] != "alpha" || r[1] != "online" || r[2] != "0.6.0" || r[3] != "Hetzner" || r[4] != "10.00 EUR/month" {
		t.Errorf("alpha row = %v", r)
	}
	if r := tbl.Rows[1]; r[1] != "offline" || r[4] != "120.00 EUR/year" {
		t.Errorf("beta row = %v", r)
	}
	if r := tbl.Rows[2]; r[1] != "-" {
		t.Errorf("unmatched row state = %v", r)
	}
	totals := res.Widgets[1].Table.Rows
	if len(totals) != 3 || totals[0][0] != "$" || totals[1][0] != "EUR" || totals[1][1] != "20.00" || totals[2][0] != "USD" {
		t.Fatalf("totals = %v", totals)
	}
	ren := res.Widgets[2].Table.Rows
	if len(ren) != 3 || ren[0][0] != "Gamma.Local" || ren[1][0] != "alpha" || ren[2][0] != "beta" {
		t.Fatalf("renewals = %v", ren)
	}

	h.SetConfig(map[string]any{"warn_days": 14, "items": []string{"alpha cost=10EUR/month renews=" + day(90)}})
	waitFor(t, "alerts resolved after renewal date moved or item removed", func() bool {
		return hasResolved(h, "renewal.alpha.due") && hasResolved(h, "renewal.gamma-local.due")
	})
}

func TestFleetErrorStillRenders(t *testing.T) {
	h := pluginsdktest.New(t, "assets", []manifest.Permission{manifest.PermAlertsRaise}, map[string]any{
		"items": []string{"alpha cost=5EUR/month"},
	})
	a := newApp()
	a.every = time.Hour
	h.Start(a.p)
	t.Cleanup(a.stop)
	waitFor(t, "config applied", func() bool { return len(a.itemsCopy()) == 1 })
	res, err := h.Render("assets", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Widgets[0].Kind != protocol.WidgetText || !strings.Contains(res.Widgets[0].Text.Text, "fleet") {
		t.Fatalf("widgets = %+v", res.Widgets)
	}
	if res.Widgets[1].Table.Rows[0][1] != "-" {
		t.Fatalf("row = %v", res.Widgets[1].Table.Rows[0])
	}
}

func TestEmptyPage(t *testing.T) {
	if w := Page(nil, nil, "", time.Now(), 14); len(w) != 1 || w[0].Kind != protocol.WidgetText {
		t.Fatalf("empty page = %+v", w)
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
