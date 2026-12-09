package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermNetListen, manifest.PermMetricsPublish, manifest.PermAlertsRaise}

func loadManifest(t *testing.T) manifest.Manifest {
	t.Helper()
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestValid(t *testing.T) {
	dir, _ := filepath.Abs(".")
	if err := regtool.Check(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	m := loadManifest(t)
	if m.ID != "heartbeat" || m.HostAPI != "^1.0" {
		t.Fatalf("id %q host_api %q", m.ID, m.HostAPI)
	}
	want := map[manifest.Permission]bool{manifest.PermNetListen: true, manifest.PermMetricsPublish: true, manifest.PermAlertsRaise: true}
	if len(m.Permissions) != len(want) {
		t.Fatalf("permissions %v", m.Permissions)
	}
	for _, p := range m.Permissions {
		if !want[p] {
			t.Errorf("unexpected permission %s", p)
		}
	}
	for _, s := range []struct {
		slot manifest.Slot
		id   string
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "checks"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"listen": json.RawMessage(`"nope"`)}); errs["listen"] == "" {
		t.Error("schema accepted a listen value without a port")
	}
}

func cfg(extra map[string]any) map[string]any {
	c := map[string]any{"listen": "127.0.0.1:0", "token_secret": testSecret, "checks": []string{"a every=1h grace=10m"}, "public_url": ""}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgainstFakeHost(t *testing.T) {
	dir := t.TempDir()
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	h := pluginsdktest.New(t, "heartbeat", perms, cfg(nil))
	a := newApp(dir, clk.now)
	t.Cleanup(a.srv.stop)
	h.Start(a.p)
	waitFor(t, "listening", func() bool { return h.Status().State == "ok" })
	addr := a.srv.boundAddr()
	if !strings.Contains(h.Status().Message, addr) {
		t.Fatalf("status %q", h.Status().Message)
	}
	url := "http://" + addr + "/ping/" + Token(testSecret, "a")

	if code, _ := do(t, "GET", url+"/start", ""); code != 200 {
		t.Fatalf("start %d", code)
	}
	clk.add(30 * time.Second)
	if code, _ := do(t, "POST", url, "done"); code != 200 {
		t.Fatalf("ping %d", code)
	}
	var up, dur bool
	for _, p := range h.Published() {
		up = up || p.Metrics["check.a.up"] == 1
		dur = dur || p.Metrics["check.a.duration_s"] == 30
	}
	if !up || !dur {
		t.Fatalf("published %+v", h.Published())
	}

	clk.add(2 * time.Hour)
	a.eng.Evaluate()
	if al := h.Alerts(); len(al) != 1 || al[0].Key != "check.a.late" {
		t.Fatalf("alerts %+v", al)
	}
	if code, _ := do(t, "POST", url+"/1", "tar: disk full"); code != 200 {
		t.Fatalf("fail ping %d", code)
	}
	if al := h.Alerts(); len(al) != 2 || al[1].Key != "check.a.failed" || !strings.Contains(al[1].Body, "disk full") {
		t.Fatalf("alerts %+v", al)
	}

	res, err := h.Render("checks", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	page, _ := json.Marshal(res)
	for _, want := range []string{"failed", "tar: disk full", "restic backup", "healthchecks:", "vzdump", "http://HOST:", Token(testSecret, "a")} {
		if !strings.Contains(string(page), want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestRestartRestoresStateViaApp(t *testing.T) {
	dir := t.TempDir()
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	h := pluginsdktest.New(t, "heartbeat", perms, cfg(nil))
	a := newApp(dir, clk.now)
	t.Cleanup(a.srv.stop)
	h.Start(a.p)
	waitFor(t, "listening", func() bool { return h.Status().State == "ok" })
	url := "http://" + a.srv.boundAddr() + "/ping/" + Token(testSecret, "a")
	do(t, "POST", url+"/3", "oops")
	want := a.eng.Rows()[0]

	h2 := pluginsdktest.New(t, "heartbeat", perms, cfg(nil))
	a2 := newApp(dir, clk.now)
	t.Cleanup(a2.srv.stop)
	h2.Start(a2.p)
	waitFor(t, "listening again", func() bool { return h2.Status().State == "ok" })
	got := a2.eng.Rows()[0]
	if got.Status != "failed" || got.Output != "oops" || got.Exit != 3 || !got.LastPing.Equal(want.LastPing) {
		t.Fatalf("after restart %+v, before %+v", got, want)
	}
}

func TestNoListenerWithoutSecretOrPermission(t *testing.T) {
	clk := &clock{time.Now()}
	h := pluginsdktest.New(t, "heartbeat", perms, cfg(map[string]any{"token_secret": ""}))
	a := newApp("", clk.now)
	t.Cleanup(a.srv.stop)
	h.Start(a.p)
	waitFor(t, "error status", func() bool { return h.Status().State == "error" })
	if a.srv.boundAddr() != "" || !strings.Contains(h.Status().Message, "token_secret") {
		t.Fatalf("listening %q status %+v", a.srv.boundAddr(), h.Status())
	}

	h2 := pluginsdktest.New(t, "heartbeat", []manifest.Permission{manifest.PermMetricsPublish, manifest.PermAlertsRaise}, cfg(nil))
	a2 := newApp("", clk.now)
	t.Cleanup(a2.srv.stop)
	h2.Start(a2.p)
	waitFor(t, "error status", func() bool { return h2.Status().State == "error" })
	if a2.srv.boundAddr() != "" || !strings.Contains(h2.Status().Message, "net.listen") {
		t.Fatalf("listening %q status %+v", a2.srv.boundAddr(), h2.Status())
	}
}

func TestValidateConfig(t *testing.T) {
	m := loadManifest(t)
	h := pluginsdktest.New(t, "heartbeat", perms, cfg(nil))
	a := newApp("", time.Now)
	t.Cleanup(a.srv.stop)
	h.Start(a.p)
	validate := func(v map[string]any) manifest.FieldErrors {
		raw := map[string]json.RawMessage{}
		for k, x := range v {
			b, _ := json.Marshal(x)
			raw[k] = b
		}
		var res protocol.ValidateConfigResult
		if err := h.Call(protocol.CallValidateConfig, protocol.ValidateConfigRequest{Values: raw}, &res); err != nil {
			t.Fatal(err)
		}
		return res.Errors
	}
	if errs := validate(cfg(nil)); len(errs) != 0 {
		t.Fatalf("valid config rejected: %v", errs)
	}
	errs := validate(cfg(map[string]any{"token_secret": "short", "listen": "localhost", "checks": []string{"a every=1h", "a every=2h", "B every=1h", "c cron=\"x\""}}))
	for _, k := range []string{"token_secret", "listen", "checks"} {
		if errs[k] == "" {
			t.Errorf("no error for %s: %v", k, errs)
		}
	}
	var many []string
	for i := 0; i <= maxChecks; i++ {
		many = append(many, "c"+string(rune('a'+i%26))+string(rune('a'+i/26))+" every=1h")
	}
	if errs := validate(cfg(map[string]any{"checks": many})); errs["checks"] == "" {
		t.Errorf("101 checks accepted")
	}
	_ = m
}

func TestDegradedOnBadLinesAndCap(t *testing.T) {
	var lines []string
	for i := 0; i < maxChecks+3; i++ {
		lines = append(lines, "c"+string(rune('a'+i%26))+string(rune('a'+i/26))+" every=1h")
	}
	lines = append(lines, "bad line")
	clk := &clock{time.Now()}
	h := pluginsdktest.New(t, "heartbeat", perms, cfg(map[string]any{"checks": lines}))
	a := newApp("", clk.now)
	t.Cleanup(a.srv.stop)
	h.Start(a.p)
	waitFor(t, "degraded", func() bool { return h.Status().State == "degraded" })
	if len(a.eng.Rows()) != maxChecks || !strings.Contains(h.Status().Message, "3 checks not used") {
		t.Fatalf("rows %d status %+v", len(a.eng.Rows()), h.Status())
	}
}

func TestSeriesWithinCap(t *testing.T) {
	var cs []Check
	for i := 0; i < maxChecks; i++ {
		c, _ := ParseCheck("c" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + " every=1h")
		cs = append(cs, c)
	}
	clk := &clock{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	sink := &fakeSink{}
	e := NewEngine(sink, clk.now, "")
	e.Apply(cs, testSecret)
	for _, c := range cs {
		e.Ping(Token(testSecret, c.Name), PingStart, 0, "")
		clk.add(time.Second)
		e.Ping(Token(testSecret, c.Name), PingSuccess, 0, "")
	}
	names := map[string]bool{}
	for _, p := range sink.pubs {
		for k := range p {
			names[k] = true
		}
	}
	if len(names) != 2*maxChecks {
		t.Fatalf("%d series, want %d", len(names), 2*maxChecks)
	}
}
