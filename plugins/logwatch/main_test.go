package main

import (
	"encoding/json"
	"fmt"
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

type jsonRaw = json.RawMessage

var perms = []manifest.Permission{manifest.PermDockerRead, manifest.PermLogsRead, manifest.PermAlertsRaise, manifest.PermMetricsPublish}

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
	if m.ID != "logwatch" {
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
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "rules"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]jsonRaw{
		"rules": jsonRaw(`["r container=web match=ERROR"]`), "quiet": jsonRaw(`"5m"`), "poll_interval": jsonRaw(`"30s"`),
	}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]jsonRaw{"poll_interval": jsonRaw(`"1s"`)}); len(errs) == 0 {
		t.Fatal("poll interval below 10s should be rejected by the schema")
	}
}

func TestValidateConfigReportsLineErrors(t *testing.T) {
	cfg := pluginsdk.Config{Values: map[string]jsonRaw{"rules": jsonRaw(
		`["ok container=a match=b", "Bad container=a match=b", "ok container=a match=c", "x container=a match=(", "y container=a"]`)}}
	msg := validateConfig(cfg)["rules"]
	for _, want := range []string{"line 2 col 1", `line 3: rule "ok" already used on line 1`, "line 4 col 21", "and 1 more"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
	if errs := validateConfig(pluginsdk.Config{Values: map[string]jsonRaw{"rules": jsonRaw(`["a container=a match=b", "", "b container=* match=x count=2 within=1m"]`)}}); len(errs) != 0 {
		t.Fatalf("valid config reported %v", errs)
	}
	var many []string
	for i := 0; i < maxRules+1; i++ {
		many = append(many, fmt.Sprintf("r%d container=a match=b", i))
	}
	b, _ := json.Marshal(many)
	if errs := validateConfig(pluginsdk.Config{Values: map[string]jsonRaw{"rules": b}}); !strings.Contains(errs["rules"], "at most 50") {
		t.Fatalf("over-limit not reported: %v", errs)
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

func start(t *testing.T, cfg map[string]any) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	h := pluginsdktest.New(t, "logwatch", perms, cfg)
	a := newApp()
	h.Start(a.p)
	n := len(cfg["rules"].([]string))
	waitFor(t, "config applied", func() bool { return len(a.snapshot().rules)+len(a.snapshot().notes) >= n })
	return h, a
}

func TestAgainstFakeHost(t *testing.T) {
	h, a := start(t, map[string]any{
		"rules": []string{`errs container=web* match="ERROR|panic" count=2 within=10m severity=critical`, `ooms container=db match=OOM`},
		"quiet": "10m",
	})
	h.SetContainers([]protocol.ContainerView{{Name: "web1", State: "running"}, {Name: "db", State: "running"}, {Name: "idle", State: "running"}, {Name: "web2", State: "exited"}})
	h.SetContainerLogs("web1", "boot\nERROR old\n")
	h.SetContainerLogs("db", "up\n")
	h.SetContainerLogs("idle", "ERROR never read\n")
	h.SetContainerLogs("web2", "ERROR never read\n")

	now := time.Now()
	a.pollOnce(now)
	if got := len(h.Alerts()); got != 0 {
		t.Fatalf("baseline poll raised %d alerts", got)
	}

	h.SetContainerLogs("web1", "boot\nERROR old\nERROR one\n")
	h.SetContainerLogs("db", "up\nkernel: OOM killed\n")
	a.pollOnce(now.Add(30 * time.Second))
	alerts := h.Alerts()
	if len(alerts) != 1 || alerts[0].Key != "rule.ooms.db" || alerts[0].Severity != "warning" || !strings.Contains(alerts[0].Body, "OOM killed") {
		t.Fatalf("alerts = %+v", alerts)
	}

	// Re-reading an unchanged log adds nothing; one more error completes count=2.
	a.pollOnce(now.Add(60 * time.Second))
	if len(h.Alerts()) != 1 {
		t.Fatalf("unchanged log raised: %+v", h.Alerts())
	}
	h.SetContainerLogs("web1", "ERROR old\nERROR one\npanic: two\n")
	a.pollOnce(now.Add(90 * time.Second))
	alerts = h.Alerts()
	if len(alerts) != 2 || alerts[1].Key != "rule.errs.web1" || alerts[1].Severity != "critical" ||
		!strings.Contains(alerts[1].Body, "ERROR one") || !strings.Contains(alerts[1].Body, "panic: two") || strings.Contains(alerts[1].Body, "ERROR old") {
		t.Fatalf("alerts = %+v", alerts)
	}

	a.pollOnce(now.Add(12 * time.Minute))
	res := h.Resolved()
	if len(res) != 2 {
		t.Fatalf("resolved = %+v", res)
	}

	pub := h.Published()
	if len(pub) == 0 {
		t.Fatal("nothing published")
	}
	var sawOne bool
	for _, p := range pub {
		for k, v := range p.Metrics {
			if !strings.HasPrefix(k, "rule.") || !strings.HasSuffix(k, ".matches") {
				t.Errorf("unexpected series %q", k)
			}
			if k == "rule.errs.matches" && v == 1 {
				sawOne = true
			}
		}
		if len(p.Metrics) != 2 {
			t.Errorf("published %v, want one series per rule", p.Metrics)
		}
	}
	if !sawOne {
		t.Errorf("rule.errs.matches never 1: %+v", pub)
	}
	if st := h.Status(); st.State != "ok" {
		t.Errorf("status = %+v", st)
	}
}

func TestRulesPageAndStatus(t *testing.T) {
	h, a := start(t, map[string]any{"rules": []string{`r container=web match=E`, "bogus line"}})
	h.SetContainers([]protocol.ContainerView{{Name: "web", State: "running"}})
	h.SetContainerLogs("web", "x\n")
	a.pollOnce(time.Now())
	h.SetContainerLogs("web", "x\nE\n")
	a.pollOnce(time.Now().Add(time.Second))

	waitFor(t, "degraded status", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "line 2") {
		t.Errorf("status message %q does not name the bad line", msg)
	}
	res, err := h.Render("rules", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Widgets) != 3 || res.Widgets[0].Kind != protocol.WidgetText || res.Widgets[1].Kind != protocol.WidgetStatus || res.Widgets[2].Kind != protocol.WidgetTable {
		t.Fatalf("widgets = %+v", res.Widgets)
	}
	row := res.Widgets[2].Table.Rows[0]
	if len(row) != len(res.Widgets[2].Table.Columns) || row[5] != "1" || !strings.HasPrefix(row[6], "firing: web") {
		t.Fatalf("row = %v", row)
	}
}

func TestEmptyRulesPage(t *testing.T) {
	h, _ := start(t, map[string]any{"rules": []string{}})
	res, err := h.Render("rules", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText {
		t.Fatalf("widgets = %+v err = %v", res.Widgets, err)
	}
}

func TestSeriesWithinPluginCap(t *testing.T) {
	var rules []string
	for i := 0; i < maxRules; i++ {
		rules = append(rules, fmt.Sprintf("r%d container=* match=E%d", i, i))
	}
	h, a := start(t, map[string]any{"rules": rules})
	h.SetSeriesCap(maxRules)
	h.SetContainers([]protocol.ContainerView{{Name: "web", State: "running"}})
	h.SetContainerLogs("web", "x\n")
	a.pollOnce(time.Now())
	pub := h.Published()
	if len(pub) != 1 || len(pub[0].Metrics) != maxRules {
		t.Fatalf("published %d series, want %d", len(pub[0].Metrics), maxRules)
	}
	if len(pub[0].Metrics) > 200 {
		t.Fatal("over the 200-series plugin cap")
	}
}

func TestOnlyFirstContainersAreRead(t *testing.T) {
	h, a := start(t, map[string]any{"rules": []string{`r container=c* match=E`}})
	var cs []protocol.ContainerView
	for i := 0; i < maxPolled+5; i++ {
		cs = append(cs, protocol.ContainerView{Name: fmt.Sprintf("c%03d", i), State: "running"})
	}
	h.SetContainers(cs)
	a.pollOnce(time.Now())
	waitFor(t, "limit note", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "first 40") {
		t.Errorf("status = %q", msg)
	}
}
