package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermHWGPU, manifest.PermMetricsPublish, manifest.PermAlertsRaise}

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
	if m.ID != "gpu" || m.HostAPI != "^1.1" {
		t.Fatalf("id=%q host_api=%q", m.ID, m.HostAPI)
	}
	want := map[manifest.Permission]bool{manifest.PermHWGPU: true, manifest.PermMetricsPublish: true, manifest.PermAlertsRaise: true}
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
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotAlertRules, "rules"}, {manifest.SlotDashboardPanel, "overview"}, {manifest.SlotHostSection, "gpus"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	raw1 := func(s string) json.RawMessage { return json.RawMessage(s) }
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"interval": raw1(`"15s"`), "temp_warn": raw1(`85`)}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{"interval": raw1(`"1s"`)}); len(errs) == 0 {
		t.Fatal("interval below 5s should be rejected by the schema")
	}
}

type env struct {
	mu  sync.Mutex
	out string
	err error
}

func (e *env) set(out string, err error) { e.mu.Lock(); e.out, e.err = out, err; e.mu.Unlock() }

func (e *env) sources() Sources {
	return Sources{
		Look: func(string) (string, error) { return "/usr/bin/nvidia-smi", nil },
		Run: func(context.Context, string, ...string) ([]byte, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return []byte(e.out), e.err
		},
		Sys: amdTree(),
	}
}

func start(t *testing.T, e *env) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	h := pluginsdktest.New(t, "gpu", perms, map[string]any{"interval": "1h", "temp_warn": 85})
	a := newApp(e.sources())
	h.Start(a.p)
	t.Cleanup(a.stop)
	waitFor(t, "first poll", func() bool { return len(h.Published()) > 0 })
	return h, a
}

func hasAlert(h *pluginsdktest.FakeHost, key string) bool {
	for _, al := range h.Alerts() {
		if al.Key == key {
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

func TestAgainstFakeHost(t *testing.T) {
	e := &env{out: fixture(t, "nvidia_2gpu_na.csv")}
	h, a := start(t, e)

	merged := map[string]float64{}
	for _, p := range h.Published() {
		for k, v := range p.Metrics {
			merged[k] = v
		}
	}
	for _, k := range []string{"gpu.0.util_pct", "gpu.0.mem_pct", "gpu.0.temp_c", "gpu.0.power_w", "gpu.1.temp_c", "gpu.amd0.util_pct", "gpu.amd0.power_w"} {
		if _, ok := merged[k]; !ok {
			t.Errorf("series %s not published; got %v", k, merged)
		}
	}
	if _, ok := merged["gpu.1.power_w"]; ok {
		t.Error("N/A power must not be published")
	}
	if st := h.Status(); st.State != "ok" || !strings.Contains(st.Message, "4 GPUs") {
		t.Fatalf("status = %+v", st)
	}
	if hasAlert(h, "gpu.0.hot") {
		t.Fatal("78 C must not alert at 85")
	}

	e.set(strings.Replace(fixture(t, "nvidia_2gpu_na.csv"), "78", "91", 1), nil)
	a.pollOnce(context.Background())
	if !hasAlert(h, "gpu.0.hot") {
		t.Fatalf("no hot alert: %+v", h.Alerts())
	}
	e.set(strings.Replace(fixture(t, "nvidia_2gpu_na.csv"), "78", "82", 1), nil)
	a.pollOnce(context.Background())
	if hasResolve(h, "gpu.0.hot") {
		t.Fatal("82 C is inside the hysteresis band and must not resolve")
	}
	e.set(strings.Replace(fixture(t, "nvidia_2gpu_na.csv"), "78", "70", 1), nil)
	a.pollOnce(context.Background())
	if !hasResolve(h, "gpu.0.hot") {
		t.Fatal("70 C must resolve")
	}

	for _, slot := range []string{"overview", "gpus"} {
		res, err := h.Render(slot, protocol.SlotContext{})
		if err != nil || len(res.Widgets) < 2 {
			t.Fatalf("render %s: %v %+v", slot, err, res)
		}
	}
	res, _ := h.Render("gpus", protocol.SlotContext{})
	var tbl *protocol.TableWidget
	for _, w := range res.Widgets {
		if w.Kind == protocol.WidgetTable {
			tbl = w.Table
		}
	}
	if tbl == nil || len(tbl.Rows) != 4 || len(tbl.Rows[0]) != len(tbl.Columns) {
		t.Fatalf("table = %+v", tbl)
	}
}

func TestDegradedOnExecFailureThenRecovers(t *testing.T) {
	e := &env{out: "Failed to initialize NVML: Driver/library version mismatch", err: errors.New("exit status 18")}
	h, a := start(t, e)
	st := h.Status()
	if st.State != "degraded" || !strings.Contains(st.Message, "nvidia-smi failed") {
		t.Fatalf("status = %+v", st)
	}
	if _, ok := mergedMetric(h, "gpu.amd0.util_pct"); !ok {
		t.Error("AMD must still be published while nvidia-smi fails")
	}
	e.set(fixture(t, "nvidia_1gpu.csv"), nil)
	a.pollOnce(context.Background())
	if st := h.Status(); st.State != "ok" {
		t.Fatalf("status after recovery = %+v", st)
	}
}

func mergedMetric(h *pluginsdktest.FakeHost, name string) (float64, bool) {
	for _, p := range h.Published() {
		if v, ok := p.Metrics[name]; ok {
			return v, true
		}
	}
	return 0, false
}

func TestNoGPUIsOK(t *testing.T) {
	h := pluginsdktest.New(t, "gpu", perms, map[string]any{"interval": "1h"})
	a := newApp(Sources{Look: func(string) (string, error) { return "", errors.New("nope") }, Sys: fstest.MapFS{}})
	h.Start(a.p)
	t.Cleanup(a.stop)
	waitFor(t, "status", func() bool { return h.Status().State != "" })
	if st := h.Status(); st.State != "ok" || !strings.Contains(st.Message, "no GPU found") {
		t.Fatalf("status = %+v", st)
	}
	if len(h.Published()) != 0 {
		t.Errorf("published %v with no GPU", h.Published())
	}
	for _, slot := range []string{"overview", "gpus"} {
		res, err := h.Render(slot, protocol.SlotContext{})
		if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText {
			t.Fatalf("%s render = %+v %v", slot, res, err)
		}
	}
}

func TestSettingsDefaultsAndValidation(t *testing.T) {
	s := readSettings(pluginsdk.Config{})
	if s.interval != 15*time.Second || s.tempWarn != 85 {
		t.Fatalf("defaults = %+v", s)
	}
	s = readSettings(pluginsdk.Config{Values: map[string]json.RawMessage{"interval": json.RawMessage(`"1s"`), "temp_warn": json.RawMessage(`70`)}})
	if s.interval != 5*time.Second || s.tempWarn != 70 {
		t.Fatalf("clamped = %+v", s)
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
