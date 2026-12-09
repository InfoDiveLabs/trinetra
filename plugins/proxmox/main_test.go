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

var perms = []manifest.Permission{manifest.PermNetOutbound, manifest.PermMetricsPublish, manifest.PermAlertsRaise}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestManifestValid(t *testing.T) {
	data, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.Check(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(data), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "proxmox" || m.Version != "0.2.0" || m.Publisher != "InfoDiveLabs" || m.HostAPI != "^1.0" {
		t.Fatalf("manifest = %+v", m)
	}
	want := map[manifest.Permission]bool{manifest.PermNetOutbound: true, manifest.PermMetricsPublish: true, manifest.PermAlertsRaise: true}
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
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "cluster"}, {manifest.SlotDashboardPanel, "overview"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{
		"url": raw(`"https://pve.lan:8006"`), "token_id": raw(`"root@pam!trinetra"`), "token_secret": raw(`"x"`),
		"verify_tls": raw(`false`), "interval": raw(`"30s"`), "watch": raw(`["100"]`), "backup_max_age": raw(`"26h"`),
	}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"interval": raw(`"1s"`)}); len(errs) == 0 {
		t.Fatal("interval below 10s should be rejected by the schema")
	}
	secret := m.ConfigSchema.Properties["token_secret"]
	pbsSecret := m.ConfigSchema.Properties["pbs_token_secret"]
	if secret.Format != manifest.FormatSecret || pbsSecret.Format != manifest.FormatSecret {
		t.Fatal("token secrets must use format secret")
	}
	if d := m.ConfigSchema.Properties["verify_tls"].Default; string(d) != "true" {
		t.Fatalf("verify_tls default = %s", d)
	}
}

func TestValidateConfig(t *testing.T) {
	good := map[string]json.RawMessage{"url": raw(`"https://pve:8006"`), "token_id": raw(`"root@pam!t"`), "token_secret": raw(`"s"`)}
	if errs := validateConfig(pluginsdk.Config{Values: good}); len(errs) != 0 {
		t.Fatalf("good config: %v", errs)
	}
	if errs := validateConfig(pluginsdk.Config{Values: map[string]json.RawMessage{}}); len(errs) != 0 {
		t.Fatalf("empty config must save (the plugin reports not configured): %v", errs)
	}
	bad := map[string]map[string]string{
		`{"url":"pve:8006","token_id":"a@b!c","token_secret":"s"}`:                                      {"url": "http"},
		`{"url":"https://pve:8006","token_id":"root","token_secret":"s"}`:                               {"token_id": "user@realm!name"},
		`{"url":"https://pve:8006","token_id":"a@b!c"}`:                                                 {"token_secret": "required"},
		`{"url":"https://pve:8006","token_id":"a@b!c","token_secret":"s","ca_pem":"junk"}`:              {"ca_pem": "certificate"},
		`{"url":"https://pve:8006","token_id":"a@b!c","token_secret":"s","pbs_url":"https://pbs:8007"}`: {"pbs_token_id": "required"},
		`{"url":"https://pve:8006","token_id":"a@b!c","token_secret":"s","watch":["web"]}`:              {"watch": "vmid"},
		`{"token_id":"a@b!c","token_secret":"s"}`:                                                       {"url": "required"},
	}
	for in, want := range bad {
		var vals map[string]json.RawMessage
		if err := json.Unmarshal([]byte(in), &vals); err != nil {
			t.Fatal(err)
		}
		errs := validateConfig(pluginsdk.Config{Values: vals})
		for field, sub := range want {
			if msg, ok := errs[field]; !ok || !strings.Contains(msg, sub) {
				t.Errorf("%s: errs[%s] = %q (all: %v), want substring %q", in, field, msg, errs, sub)
			}
		}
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

func hasAlert(h *pluginsdktest.FakeHost, key, sev string) bool {
	for _, a := range h.Alerts() {
		if a.Key == key && (sev == "" || a.Severity == sev) {
			return true
		}
	}
	return false
}

func hasResolve(h *pluginsdktest.FakeHost, key string) bool {
	for _, r := range h.Resolved() {
		if r.Key == key {
			return true
		}
	}
	return false
}

func publishedHas(h *pluginsdktest.FakeHost, names ...string) bool {
	seen := map[string]bool{}
	for _, p := range h.Published() {
		for n := range p.Metrics {
			seen[n] = true
		}
	}
	for _, n := range names {
		if !seen[n] {
			return false
		}
	}
	return true
}

func cfgFor(pve *fakePVE, pbs *fakePBS) map[string]any {
	c := map[string]any{"interval": "40ms", "verify_tls": false, "backup_max_age": "26h"}
	if pve != nil {
		c["url"], c["token_id"], c["token_secret"] = pve.URL, pveTokID, tokSecret
	}
	if pbs != nil {
		c["pbs_url"], c["pbs_token_id"], c["pbs_token_secret"] = pbs.URL, pbsTokID, tokSecret
	}
	return c
}

func start(t *testing.T, cfg map[string]any, tweak func(*pluginsdktest.FakeHost, *app)) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	h := pluginsdktest.New(t, "proxmox", perms, cfg)
	a := newApp()
	a.now = fixedClock
	if tweak != nil {
		tweak(h, a)
	}
	h.Start(a.p)
	t.Cleanup(a.stop)
	return h, a
}

func TestAgainstFakeHost(t *testing.T) {
	pve, pbs := newFakePVE(t), newFakePBS(t)
	h, _ := start(t, cfgFor(pve, pbs), nil)

	waitFor(t, "series", func() bool {
		return publishedHas(h, "vm.100.cpu_pct", "vm.100.mem_pct", "vm.100.up", "vm.201.up", "node.pve1.cpu_pct", "node.pve2.mem_pct", "storage.pve1.local.used_pct")
	})
	for _, p := range h.Published() {
		if len(p.Metrics) > 200 {
			t.Fatalf("publish carries %d series", len(p.Metrics))
		}
	}
	waitFor(t, "backup alerts", func() bool {
		return hasAlert(h, "backup.101.stale", "warning") && hasAlert(h, "backup.main.failed", "") && hasAlert(h, "backup.offsite.failed", "")
	})
	waitFor(t, "status ok", func() bool { return h.Status().State == "ok" })
	if msg := h.Status().Message; !strings.Contains(msg, "2 nodes") || !strings.Contains(msg, "4 guests") || !strings.Contains(msg, "2 datastores") {
		t.Fatalf("status = %+v", h.Status())
	}
	if hasAlert(h, "vm.201.down", "") || hasAlert(h, "vm.100.down", "") {
		t.Fatal("healthy fleet raised a guest alert")
	}

	pve.edit(t, "vm", func(it []map[string]any) { setField(it, "vmid", float64(100), "status", "stopped") })
	waitFor(t, "down alert", func() bool { return hasAlert(h, "vm.100.down", "critical") })
	pve.edit(t, "vm", func(it []map[string]any) { setField(it, "vmid", float64(100), "status", "running") })
	waitFor(t, "down resolved", func() bool { return hasResolve(h, "vm.100.down") })

	pve.edit(t, "nodes", func(it []map[string]any) { setField(it, "node", "pve2", "status", "offline") })
	waitFor(t, "node offline", func() bool { return hasAlert(h, "node.pve2.offline", "critical") })

	pve.edit(t, "storage", func(it []map[string]any) { setField(it, "id", "storage/pve1/local-lvm", "disk", float64(190<<30)) })
	waitFor(t, "storage full", func() bool { return hasAlert(h, "storage.pve1.local-lvm.full", "warning") })

	page, err := h.Render("cluster", protocol.SlotContext{})
	if err != nil || len(page.Widgets) < 5 {
		t.Fatalf("cluster page: %v %d widgets", err, len(page.Widgets))
	}
	panel, err := h.Render("overview", protocol.SlotContext{})
	if err != nil || len(panel.Widgets) < 3 {
		t.Fatalf("overview: %v %d widgets", err, len(panel.Widgets))
	}
}

func TestAuthFailureDegradesAndKeepsAlerts(t *testing.T) {
	pve := newFakePVE(t)
	h, _ := start(t, cfgFor(pve, nil), nil)
	waitFor(t, "ok", func() bool { return h.Status().State == "ok" })
	pve.edit(t, "vm", func(it []map[string]any) { setField(it, "vmid", float64(101), "status", "stopped") })
	waitFor(t, "alert", func() bool { return hasAlert(h, "vm.101.down", "") })

	pve.setFail(401)
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "authentication failed") || !strings.Contains(msg, "PVE") {
		t.Fatalf("status = %q", msg)
	}
	time.Sleep(150 * time.Millisecond)
	if hasResolve(h, "vm.101.down") {
		t.Fatal("an outage resolved a real alert")
	}
	pve.setFail(0)
	waitFor(t, "recovered", func() bool { return h.Status().State == "ok" })

	pve.setFail(502)
	waitFor(t, "5xx degraded", func() bool { return strings.Contains(h.Status().Message, "502") })
	if h.Status().State != "degraded" {
		t.Fatalf("status = %+v", h.Status())
	}
	for _, l := range h.Logs() {
		if strings.Contains(l.Message, tokSecret) {
			t.Fatalf("secret in log: %q", l.Message)
		}
	}
	if strings.Contains(h.Status().Message, tokSecret) {
		t.Fatal("secret in status")
	}
}

func TestTimeoutDegrades(t *testing.T) {
	pve := newFakePVE(t)
	pve.mu.Lock()
	pve.delay = 600 * time.Millisecond
	pve.mu.Unlock()
	h, _ := start(t, cfgFor(pve, nil), func(_ *pluginsdktest.FakeHost, a *app) { a.timeout = 80 * time.Millisecond })
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "timed out") {
		t.Fatalf("status = %q", msg)
	}
}

func TestPBSFailureDoesNotHidePVE(t *testing.T) {
	pve, pbs := newFakePVE(t), newFakePBS(t)
	pbs.setFail(500)
	h, _ := start(t, cfgFor(pve, pbs), nil)
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "PBS") || !strings.Contains(msg, "500") {
		t.Fatalf("status = %q", msg)
	}
	waitFor(t, "pve series", func() bool { return publishedHas(h, "vm.100.up") })
}

func TestSelfSignedCertWithDefaultsReportsClearly(t *testing.T) {
	pve := newFakePVE(t)
	cfg := cfgFor(pve, nil)
	cfg["verify_tls"] = true
	h, _ := start(t, cfg, nil)
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "certificate") || !strings.Contains(msg, "ca_pem") {
		t.Fatalf("status = %q", msg)
	}
	cfg["ca_pem"] = pve.caPEM()
	h.SetConfig(cfg)
	waitFor(t, "ok with ca_pem", func() bool { return h.Status().State == "ok" })
}

func TestNotConfigured(t *testing.T) {
	h, _ := start(t, map[string]any{}, nil)
	waitFor(t, "status", func() bool { return h.Status().State == "degraded" })
	if !strings.Contains(h.Status().Message, "not configured") {
		t.Fatalf("status = %+v", h.Status())
	}
	for _, slot := range []string{"cluster", "overview"} {
		res, err := h.Render(slot, protocol.SlotContext{})
		if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText {
			t.Fatalf("%s: %v %+v", slot, err, res.Widgets)
		}
	}
}

func TestSeriesLimitRejectionIsVisible(t *testing.T) {
	pve := newFakePVE(t)
	h, _ := start(t, cfgFor(pve, nil), func(h *pluginsdktest.FakeHost, _ *app) { h.SetSeriesCap(8) })
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if msg := h.Status().Message; !strings.Contains(msg, "series limit") {
		t.Fatalf("status = %q", msg)
	}
}

func TestRemovingPBSResolvesItsAlerts(t *testing.T) {
	pve, pbs := newFakePVE(t), newFakePBS(t)
	h, _ := start(t, cfgFor(pve, pbs), nil)
	waitFor(t, "failed alert", func() bool { return hasAlert(h, "backup.main.failed", "") })
	h.SetConfig(cfgFor(pve, nil))
	waitFor(t, "resolved", func() bool { return hasResolve(h, "backup.main.failed") && hasResolve(h, "backup.101.stale") })
}

func TestLargeClusterIsCapped(t *testing.T) {
	pve := newFakePVE(t)
	var list []map[string]any
	for i := 0; i < 900; i++ {
		list = append(list, map[string]any{"id": "qemu/x", "type": "qemu", "vmid": 1000 + i, "name": "g", "node": "pve1", "status": "running",
			"cpu": float64(i%50) / 100, "maxcpu": 2, "mem": 100, "maxmem": 1000, "uptime": 10})
	}
	b, _ := json.Marshal(map[string]any{"data": list})
	pve.set("vm", b)
	h, a := start(t, cfgFor(pve, nil), nil)
	waitFor(t, "series", func() bool { return len(h.Published()) > 0 })
	for _, p := range h.Published() {
		if len(p.Metrics) > 200 {
			t.Fatalf("publish carries %d series", len(p.Metrics))
		}
	}
	waitFor(t, "status", func() bool { return strings.Contains(h.Status().Message, "40 of 900") })
	if h.Status().State != "ok" {
		t.Fatalf("truncation by design must not degrade: %+v", h.Status())
	}
	v := a.view()
	page := clusterPage(v)
	for _, w := range page {
		if w.Table != nil && (len(w.Table.Rows) > protocol.MaxTableRows || len(w.Table.Columns) > protocol.MaxTableColumns) {
			t.Fatalf("table %q has %d rows, %d columns", w.Title, len(w.Table.Rows), len(w.Table.Columns))
		}
	}
	if len(page) > protocol.MaxWidgetsPerSlot {
		t.Fatalf("%d widgets", len(page))
	}
}
