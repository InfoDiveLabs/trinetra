package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func loadManifest(t *testing.T) manifest.Manifest {
	t.Helper()
	b, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := strings.Repeat("0", 64)
	b = []byte(strings.Replace(string(b), `"binaries": []`, `"binaries": [{"os":"linux","arch":"amd64","sha256":"`+sum+`","size":1}]`, 1))
	m, err := manifest.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestValid(t *testing.T) {
	m := loadManifest(t)
	if m.ID != "mcp" || m.HostAPI != "^1.1" {
		t.Fatalf("id %q host_api %q", m.ID, m.HostAPI)
	}
	want := map[manifest.Permission]bool{
		manifest.PermNetListen: true, manifest.PermMetricsRead: true, manifest.PermAlertsRead: true,
		manifest.PermFleetRead: true, manifest.PermDockerRead: true,
	}
	if len(m.Permissions) != len(want) {
		t.Fatalf("permissions %v", m.Permissions)
	}
	for _, p := range m.Permissions {
		if !want[p] {
			t.Errorf("unexpected permission %s", p)
		}
	}
	if _, ok := m.SlotDecl(manifest.SlotSettingsForm, "settings"); !ok {
		t.Error("settings.form/settings slot missing")
	}
}

func TestManifestDefaults(t *testing.T) {
	m := loadManifest(t)
	vals := manifest.WithDefaults(m.ConfigSchema, nil)
	if got := string(vals["listen"]); got != `"127.0.0.1:9471"` {
		t.Errorf("listen default %s", got)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"listen": json.RawMessage(`"nope"`)}); errs["listen"] == "" {
		t.Error("schema accepted a listen value without a port")
	}
}

func TestAgainstFakeHost(t *testing.T) {
	m := loadManifest(t)
	h := pluginsdktest.New(t, "mcp", m.Permissions, map[string]any{"listen": "127.0.0.1:0", "token": "s3cret"})
	h.SetSnapshot(protocol.DashboardView{CPU: 12.5})
	h.SetFleetNodes([]protocol.NodeSummary{{ID: "n1", Name: "web", State: "online"}})
	h.SetContainers([]protocol.ContainerView{{Name: "db"}})
	h.SetActiveAlerts([]protocol.AlertRecord{{Key: "cpu.high"}})
	h.SetAlertHistory([]protocol.AlertRecord{{Key: "disk.full", Time: 50}})
	h.SetSeries("cpu.usage", []protocol.SeriesPoint{{TS: 100, Min: 1, Avg: 2, Max: 3}})
	p, srv := newPlugin()
	t.Cleanup(srv.close)
	h.Start(p)
	waitFor(t, "status ok", func() bool { return h.Status().State == "ok" })
	if want := "serving on " + srv.addr() + "/mcp"; h.Status().Message != want {
		t.Fatalf("status %q want %q", h.Status().Message, want)
	}

	c := &client{t: t, url: "http://" + srv.addr() + "/mcp", token: "s3cret"}
	init := c.rpc(1, "initialize", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`)
	if init.Error != nil || !strings.Contains(string(init.Result), `"protocolVersion":"2025-11-25"`) {
		t.Fatalf("initialize: %+v", init)
	}
	for _, tc := range []struct{ tool, args, want string }{
		{"get_status", `{}`, `12.5`},
		{"list_alerts", `{}`, `cpu.high`},
		{"list_nodes", `{}`, `web`},
		{"list_containers", `{}`, `db`},
		{"alert_history", `{"from":0,"to":100}`, `disk.full`},
		{"query_series", `{"metric":"cpu.usage","from":0,"to":200}`, `\"avg\":2`},
	} {
		r := c.rpc(3, "tools/call", `{"name":"`+tc.tool+`","arguments":`+tc.args+`}`)
		if r.Error != nil || !strings.Contains(string(r.Result), tc.want) || strings.Contains(string(r.Result), `"isError":true`) {
			t.Errorf("%s: %+v", tc.tool, r)
		}
	}

	h.SetConfig(map[string]any{"listen": "127.0.0.1:0", "token": "other"})
	waitFor(t, "token changed", func() bool { return srv.settings().token == "other" })
	if code, _ := c.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); code != 401 {
		t.Fatalf("old token status %d", code)
	}
}

func TestValidateSettings(t *testing.T) {
	m := loadManifest(t)
	h := pluginsdktest.New(t, "mcp", m.Permissions, map[string]any{"listen": "127.0.0.1:0", "token": "x"})
	p, srv := newPlugin()
	t.Cleanup(srv.close)
	h.Start(p)
	check := func(values string) manifest.FieldErrors {
		var vals map[string]json.RawMessage
		_ = json.Unmarshal([]byte(values), &vals)
		var res protocol.ValidateConfigResult
		if err := h.Call(protocol.CallValidateConfig, protocol.ValidateConfigRequest{Values: vals}, &res); err != nil {
			t.Fatal(err)
		}
		return res.Errors
	}
	if e := check(`{"listen":"localhost","token":"x"}`); e["listen"] == "" {
		t.Errorf("bad listen accepted: %v", e)
	}
	if e := check(`{"listen":"127.0.0.1:9471","token":""}`); e["token"] == "" {
		t.Errorf("empty token accepted: %v", e)
	}
	if e := check(`{"listen":"127.0.0.1:9471","token":"x"}`); len(e) != 0 {
		t.Errorf("valid settings rejected: %v", e)
	}
}

func TestEmptyTokenDoesNotListen(t *testing.T) {
	m := loadManifest(t)
	h := pluginsdktest.New(t, "mcp", m.Permissions, map[string]any{"listen": "127.0.0.1:0", "token": ""})
	p, srv := newPlugin()
	t.Cleanup(srv.close)
	h.Start(p)
	waitFor(t, "status error", func() bool { return h.Status().State == "error" })
	if srv.addr() != "" {
		t.Fatalf("listening on %s without a token", srv.addr())
	}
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

func TestAlertHistoryNeedsAlertsRead(t *testing.T) {
	h := pluginsdktest.New(t, "mcp", []manifest.Permission{manifest.PermNetListen, manifest.PermMetricsRead}, map[string]any{"listen": "127.0.0.1:0", "token": "s3cret"})
	p, srv := newPlugin()
	t.Cleanup(srv.close)
	h.Start(p)
	waitFor(t, "status ok", func() bool { return h.Status().State == "ok" })
	c := &client{t: t, url: "http://" + srv.addr() + "/mcp", token: "s3cret"}
	r := c.rpc(1, "tools/call", `{"name":"alert_history","arguments":{}}`)
	if r.Error != nil || !strings.Contains(string(r.Result), `"isError":true`) || !strings.Contains(string(r.Result), "not permitted") {
		t.Fatalf("%+v", r)
	}
}
