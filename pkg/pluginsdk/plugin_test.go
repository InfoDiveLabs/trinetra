package pluginsdk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSDKHelloAndConfigAgainstFakeHost(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermMetricsPublish}, map[string]any{"url": "http://x", "n": 3})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	hello := p.Hello()
	if hello.PluginID != "probe" || hello.NodeID != "fake-node" || hello.HostAPI != "1.3" || len(hello.Granted) != 1 {
		t.Fatalf("%+v", hello)
	}
	cfg := p.Config()
	if cfg.String("url") != "http://x" || cfg.Int("n") != 3 || cfg.Revision != 1 {
		t.Fatalf("%+v", cfg)
	}
}

func TestSDKConfigUpdateCallsOnConfig(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, map[string]any{"n": 1})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	var mu sync.Mutex
	var seen []int64
	p.OnConfig(func(c pluginsdk.Config) {
		mu.Lock()
		seen = append(seen, c.Int("n"))
		mu.Unlock()
	})
	h.Start(p)
	h.SetConfig(map[string]any{"n": 2})
	waitFor(t, "config update", func() bool { return p.Config().Int("n") == 2 })
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 || seen[0] != 1 || seen[len(seen)-1] != 2 {
		t.Fatalf("seen %v", seen)
	}
	if p.Config().Revision != 2 {
		t.Fatalf("revision %d", p.Config().Revision)
	}
}

func TestSDKServesRenderSlot(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleSlot("main", func(ctx context.Context, req protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Stat("Up", "99", "%"), pluginsdk.Text("T", req.Context.Node)}, nil
	})
	p.HandleSlot("boom", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		panic("kaboom")
	})
	h.Start(p)
	out, err := h.Render("main", protocol.SlotContext{Node: "n1"})
	if err != nil || len(out.Widgets) != 2 || out.Widgets[0].Stat.Value != "99" || out.Widgets[1].Text.Text != "n1" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := h.Render("missing", protocol.SlotContext{}); err == nil {
		t.Fatal("unknown slot rendered")
	}
	if _, err := h.Render("boom", protocol.SlotContext{}); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic not contained: %v", err)
	}
	if _, err := h.Render("main", protocol.SlotContext{}); err != nil {
		t.Fatalf("plugin dead after panic: %v", err)
	}
}

func TestSDKServesInvokeAction(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleAction("echo", func(ctx context.Context, req protocol.ActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: req.Params["m"] + "/" + string(req.User.Role)}, nil
	})
	p.HandleAction("fail", func(context.Context, protocol.ActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, errors.New("nope")
	})
	p.HandleValidateConfig(func(c pluginsdk.Config) manifest.FieldErrors {
		if c.String("url") == "" {
			return manifest.FieldErrors{"url": "required"}
		}
		return nil
	})
	h.Start(p)
	res, err := h.Invoke(protocol.ActionRequest{Action: "echo", Params: map[string]string{"m": "hi"}})
	if err != nil || !res.OK || res.Message != "hi/admin" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := h.Invoke(protocol.ActionRequest{Action: "fail"}); err == nil || err.Error() != "nope" {
		t.Fatalf("%v", err)
	}
	if _, err := h.Invoke(protocol.ActionRequest{Action: "ghost"}); err == nil {
		t.Fatal("unknown action ran")
	}
	var vr protocol.ValidateConfigResult
	if err := h.Call(protocol.CallValidateConfig, protocol.ValidateConfigRequest{Values: map[string]json.RawMessage{}}, &vr); err != nil || vr.Errors["url"] != "required" {
		t.Fatalf("%+v %v", vr, err)
	}
}

func TestSDKRejectsWrongCoreToken(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleSlot("main", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) { return nil, nil })
	h.Start(p)
	for _, tok := range []string{"wrong", ""} {
		conn, err := net.Dial("unix", h.PluginSocket())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_ = protocol.WriteFrame(conn, protocol.Hello{Hello: protocol.PluginHelloMagic, Version: protocol.PluginProtocolVersion, Token: tok})
		var resp struct {
			Hello string `json:"hello"`
			Error string `json:"error"`
		}
		if err := protocol.ReadFrame(bufio.NewReader(conn), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Hello != "" || resp.Error == "" {
			t.Fatalf("token %q accepted: %+v", tok, resp)
		}
		conn.Close()
	}
	if _, err := h.Render("main", protocol.SlotContext{}); err != nil {
		t.Fatalf("legit call after bad tokens: %v", err)
	}
}

func TestSDKPublishAndAlert(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermMetricsPublish, manifest.PermAlertsRaise}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	resp, err := p.Publish(0, map[string]float64{"a": 1, "b": 2})
	if err != nil || resp.Accepted != 2 {
		t.Fatalf("%+v %v", resp, err)
	}
	if pub := h.Published(); len(pub) != 1 || pub[0].Metrics["b"] != 2 {
		t.Fatalf("%+v", pub)
	}
	if err := p.RaiseAlert("check.down", "critical", "Down", "body"); err != nil {
		t.Fatal(err)
	}
	if err := p.ResolveAlert("check.down", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := p.ReportStatus("degraded", "slow"); err != nil {
		t.Fatal(err)
	}
	p.Logf("info", "hello %d", 5)
	a := h.Alerts()
	if len(a) != 1 || a[0].Key != "check.down" || a[0].Severity != "critical" || a[0].Title != "Down" || a[0].Body != "body" {
		t.Fatalf("%+v", a)
	}
	if r := h.Resolved(); len(r) != 1 || r[0].Body != "ok" {
		t.Fatalf("%+v", r)
	}
	if s := h.Status(); s.State != "degraded" || s.Message != "slow" {
		t.Fatalf("%+v", s)
	}
	if l := h.Logs(); len(l) != 1 || l[0].Message != "hello 5" {
		t.Fatalf("%+v", l)
	}
}

func TestSDKPublishDeniedWithoutGrant(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.Publish(0, map[string]float64{"a": 1}); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
	if err := p.RaiseAlert("k", "info", "t", ""); err == nil {
		t.Fatal("raise allowed without grant")
	}
}

func TestSDKSeriesBuilderPrefixesNamespace(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleSlot("chart", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Timeseries("Latency", "ms", pluginsdk.Series("latency_ms", "p50"), protocol.SeriesRef{Metric: "cpu"})}, nil
	})
	p.HandleAction("show", func(context.Context, protocol.ActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Widgets: []protocol.Widget{pluginsdk.Timeseries("x", "", pluginsdk.Series("m", ""))}}, nil
	})
	h.Start(p)
	out, err := h.Render("chart", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	refs := out.Widgets[0].Timeseries.Series
	if refs[0].Metric != "plugin.probe.latency_ms" || refs[0].Label != "p50" || refs[1].Metric != "cpu" {
		t.Fatalf("%+v", refs)
	}
	res, err := h.Invoke(protocol.ActionRequest{Action: "show"})
	if err != nil || res.Widgets[0].Timeseries.Series[0].Metric != "plugin.probe.m" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestWidgetBuilders(t *testing.T) {
	if w := pluginsdk.StatTone(pluginsdk.Stat("a", "1", ""), "crit"); w.Stat.Tone != "crit" || w.Kind != protocol.WidgetStat {
		t.Fatalf("%+v", w)
	}
	if w := pluginsdk.Table("t", []string{"a"}, [][]string{{"1"}}); w.Kind != protocol.WidgetTable || w.Table.Rows[0][0] != "1" {
		t.Fatal("table")
	}
	if w := pluginsdk.KV("k", protocol.KV{Key: "a", Value: "b"}); w.KV.Items[0].Value != "b" {
		t.Fatal("kv")
	}
	if w := pluginsdk.Log("l", []string{"x"}); w.Log.Lines[0] != "x" {
		t.Fatal("log")
	}
	if w := pluginsdk.Status("s", protocol.StatusItem{Name: "a", State: "up"}); w.Status.Items[0].State != "up" {
		t.Fatal("status")
	}
	if w := pluginsdk.Action("restart", map[string]string{"c": "x"}); w.Action.Action != "restart" {
		t.Fatal("action")
	}
	if w := pluginsdk.Form("f", "save", "Save", protocol.FormField{Name: "a", Label: "A", Type: "string"}); w.Form.Action != "save" || w.Form.Submit != "Save" {
		t.Fatal("form")
	}
}

func TestConfigAccessors(t *testing.T) {
	c := pluginsdk.Config{Values: map[string]json.RawMessage{
		"s": json.RawMessage(`"hi"`), "i": json.RawMessage(`42`), "f": json.RawMessage(`1.5`), "b": json.RawMessage(`true`),
		"d": json.RawMessage(`"90s"`), "l": json.RawMessage(`["a","b"]`), "bad": json.RawMessage(`{}`),
	}}
	if c.String("s") != "hi" || c.Int("i") != 42 || c.Float("f") != 1.5 || !c.Bool("b") || c.Duration("d") != 90*time.Second {
		t.Fatalf("%+v", c)
	}
	if l := c.Strings("l"); len(l) != 2 || l[1] != "b" {
		t.Fatalf("%v", l)
	}
	for _, k := range []string{"missing", "bad"} {
		if c.String(k) != "" || c.Int(k) != 0 || c.Float(k) != 0 || c.Bool(k) || c.Duration(k) != 0 || c.Strings(k) != nil {
			t.Errorf("%s: non-zero from bad input", k)
		}
	}
}

func TestSDKRunFailsWithoutEnv(t *testing.T) {
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.SetEnv(func(string) string { return "" })
	if err := p.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded without environment")
	}
}

func TestSDKIsStdlibOnly(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "./...").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	const mod = "github.com/InfoDiveLabs/trinetra/"
	allowed := map[string]bool{
		mod + "internal/plugin": true, mod + "internal/core": true, mod + "internal/config": true, mod + "internal/update": true,
		mod + "pkg/pluginsdk": true, mod + "pkg/pluginsdk/pluginsdktest": true,
		mod + "sdk/manifest": true, mod + "sdk/protocol": true, mod + "sdk/internal/semver": true,
	}
	for _, line := range strings.Fields(string(out)) {
		first := strings.SplitN(line, "/", 2)[0]
		if !strings.Contains(first, ".") {
			continue
		}
		if !allowed[line] {
			t.Errorf("non-stdlib dependency: %s", line)
		}
	}
}

func TestSDKReadCalls(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermDockerRead, manifest.PermLogsRead, manifest.PermMetricsRead, manifest.PermAlertsRead}, nil)
	h.SetContainers([]protocol.ContainerView{{Name: "web", State: "running", CPUPct: 3, MemMiB: 40}})
	h.SetContainerLogs("web", "line1\nline2")
	h.SetSeries("cpu", []protocol.SeriesPoint{{TS: 10, Avg: 1.5}})
	h.SetActiveAlerts([]protocol.AlertRecord{{Key: "cpu"}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	cs, err := p.Containers()
	if err != nil || len(cs) != 1 || cs[0].Name != "web" || cs[0].MemMiB != 40 {
		t.Fatalf("%+v %v", cs, err)
	}
	logs, err := p.ContainerLogs("web", 50)
	if err != nil || logs != "line1\nline2" {
		t.Fatalf("%q %v", logs, err)
	}
	pts, err := p.Series("cpu", 0, 100, 0)
	if err != nil || len(pts) != 1 || pts[0].Avg != 1.5 {
		t.Fatalf("%+v %v", pts, err)
	}
	al, err := p.ActiveAlerts()
	if err != nil || len(al) != 1 || al[0].Key != "cpu" {
		t.Fatalf("%+v %v", al, err)
	}
}

func TestSDKReadCallsDeniedWithoutGrant(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermDockerRead}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.ContainerLogs("web", 10); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("logs without logs.read: %v", err)
	}
	if _, err := p.ActiveAlerts(); err == nil {
		t.Fatal("alerts without alerts.read")
	}
}

func TestSDKNodeSeries(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermMetricsRead, manifest.PermFleetRead}, nil)
	h.SetSeries("cpu", []protocol.SeriesPoint{{TS: 1, Avg: 1}})
	h.SetNodeSeries("n2", "cpu", []protocol.SeriesPoint{{TS: 2, Avg: 7}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	pts, err := p.NodeSeries("n2", "cpu", 0, 100, 0)
	if err != nil || len(pts) != 1 || pts[0].Avg != 7 {
		t.Fatalf("%+v %v", pts, err)
	}
	if pts, err := p.NodeSeries("", "cpu", 0, 100, 0); err != nil || len(pts) != 1 || pts[0].Avg != 1 {
		t.Fatalf("local %+v %v", pts, err)
	}
}

func TestSDKAlertHistory(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermAlertsRead}, nil)
	h.SetAlertHistory([]protocol.AlertRecord{{Key: "old", Time: 5}, {Key: "a", Time: 50}, {Key: "b", Time: 60}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	got, err := p.AlertHistory(10, 55, 0)
	if err != nil || len(got) != 1 || got[0].Key != "a" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSDKAlertHistoryNeedsAlertsRead(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermMetricsRead}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.AlertHistory(0, 0, 10); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
}

func TestSDKNodeSeriesNeedsFleetRead(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermMetricsRead}, nil)
	h.SetNodeSeries("n2", "cpu", []protocol.SeriesPoint{{TS: 2}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.NodeSeries("n2", "cpu", 0, 100, 0); err == nil || !strings.Contains(err.Error(), "fleet.read") {
		t.Fatalf("%v", err)
	}
}

func TestSDKHelloRefusedAsIncompatibleFailsFast(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	h.RefuseHello("plugin_version \"1.0.0\" does not match installed \"2.0.0\": " + protocol.ErrIncompatible.Error())
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	env := h.Env()
	p.SetEnv(func(k string) string { return env[k] })
	start := time.Now()
	err := p.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "does not match installed") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("retried for %v", d)
	}
}
