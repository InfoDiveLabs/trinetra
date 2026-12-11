package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type hostRig struct {
	h    *Host
	reg  *Registrar
	tk   *control.Tokens
	inv  *fakeInv
	core *fakeCore

	fleet core.FleetAPI
	nodes map[string]core.API
}

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	tk := control.NewTokens()
	reg := NewRegistrar(tk)
	inv := newFakeInv()
	dir := t.TempDir()
	fc := &fakeCore{}
	rig := &hostRig{reg: reg, tk: tk, inv: inv, core: fc, nodes: map[string]core.API{}}
	var out []AlertOut
	book, err := OpenAlertBook(filepath.Join(dir, "alerts.json"), func(a AlertOut) { out = append(out, a) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHost(HostDeps{
		Inventory: func() plugin.Inventory { return inv }, Registrar: reg,
		Series: NewSeriesGate(dir, func(int64, map[string]float64) bool { return true }, nil),
		Alerts: book, Logs: NewLogSink(errlog.Logger{}, nil), Core: fc, NodeID: "node-1", CoreVersion: "v9",
		Fleet: func() core.FleetAPI { return rig.fleet },
		NodeAPI: func(id string) (core.API, error) {
			if n, ok := rig.nodes[id]; ok {
				return n, nil
			}
			return nil, core.ErrNoSuchNode
		},
	})
	rig.h = h
	return rig
}

func (r *hostRig) enableNoHello(t *testing.T, id string, perms ...manifest.Permission) {
	t.Helper()
	r.inv.add(enabledPlugin(id, perms...))
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
}

// enable registers an enabled plugin and completes its Hello.
func (r *hostRig) enable(t *testing.T, id string, perms ...manifest.Permission) {
	t.Helper()
	r.enableNoHello(t, id, perms...)
	p, _ := r.inv.Get(id)
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func TestHelloReturnsGrantAndRejectsIncompatible(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermMetricsRead)
	probe, _ := r.inv.Get("probe")
	resp, err := r.h.Hello("probe", identityReq(t, probe.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	if resp.PluginID != "probe" || resp.NodeID != "node-1" || resp.TrinetraVersion != "v9" || resp.HostAPI != "1.5" ||
		len(resp.Granted) != 1 || resp.Granted[0] != manifest.PermMetricsRead {
		t.Fatalf("%+v", resp)
	}
	if !r.h.Connected("probe") {
		t.Fatal("not connected")
	}
	if _, err := r.h.Hello("probe", protocol.HelloRequest{HostAPI: "2.0"}); !errors.Is(err, protocol.ErrIncompatible) {
		t.Fatalf("2.0: %v", err)
	}
	if _, err := r.h.Hello("probe", protocol.HelloRequest{HostAPI: "1.9"}); !errors.Is(err, protocol.ErrIncompatible) {
		t.Fatalf("1.9: %v", err)
	}
	if _, err := r.h.Hello("probe", protocol.HelloRequest{HostAPI: "garbage"}); err == nil {
		t.Fatal("garbage accepted")
	}
	r.inv.add(plugin.Installed{ID: "off", State: plugin.StateInstalled})
	_, _ = r.reg.Register("off", nil, false)
	if _, err := r.h.Hello("off", identityReq(t, probe.Manifest)); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("disabled: %v", err)
	}
	_, _ = r.reg.Register("devp", nil, true)
	if resp, err := r.h.Hello("devp", protocol.HelloRequest{HostAPI: "1.0"}); err != nil || !resp.Dev {
		t.Fatalf("dev: %+v %v", resp, err)
	}
	if r.h.Connected("off") {
		t.Fatal("rejected hello marked connected")
	}
}

func TestGetConfigAppliesDefaults(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe")
	r.inv.cfg["probe"] = protocol.ConfigResponse{Revision: 3, Values: map[string]json.RawMessage{}}
	c, err := r.h.GetConfig("probe")
	if err != nil || c.Revision != 3 || string(c.Values["n"]) != "7" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestWatchConfigLatestWins(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe")
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := r.h.WatchConfig(ctx, "probe")
	if err != nil {
		t.Fatal(err)
	}
	probe, _ := r.inv.Get("probe")
	_, _ = r.h.Hello("probe", identityReq(t, probe.Manifest))
	for i := 1; i <= 5; i++ {
		r.h.Notify("probe", protocol.ConfigResponse{Revision: int64(i)})
	}
	got := <-ch
	if got.Revision != 5 || string(got.Values["n"]) != "7" {
		t.Fatalf("%+v", got)
	}
	select {
	case extra := <-ch:
		t.Fatalf("extra %+v", extra)
	default:
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for r.h.Connected("probe") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r.h.Connected("probe") {
		t.Fatal("still connected after stream close")
	}
	r.h.Notify("probe", protocol.ConfigResponse{Revision: 9})
}

func TestSnapshotStripsContainersWithoutDockerRead(t *testing.T) {
	r := newHostRig(t)
	r.core.snap = protocol.DashboardView{CPU: 5, ContainersRunning: 2, ContainersTotal: 3,
		TopCPUContainers: []protocol.ContainerView{{Name: "a"}}, TopMemContainers: []protocol.ContainerView{{Name: "a"}}}
	r.enable(t, "plain", manifest.PermMetricsRead)
	v, err := r.h.Snapshot("plain")
	if err != nil || v.CPU != 5 || v.ContainersRunning != 0 || v.ContainersTotal != 0 || v.TopCPUContainers != nil || v.TopMemContainers != nil {
		t.Fatalf("%+v %v", v, err)
	}
	r.enable(t, "docker", manifest.PermMetricsRead, manifest.PermDockerRead)
	v, _ = r.h.Snapshot("docker")
	if v.ContainersRunning != 2 || len(v.TopCPUContainers) != 1 {
		t.Fatalf("%+v", v)
	}
}

func TestSeriesRefusesOtherPluginNamespace(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermMetricsRead)
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "plugin.other.x"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "plugin.probe.x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "plugin.probexx.x"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("prefix confusion: %v", err)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu"}); err != nil {
		t.Fatal(err)
	}
}

func TestHostRechecksGrant(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "bare")
	calls := map[string]func() error{
		"publish": func() error { _, e := r.h.PublishSeries("bare", protocol.PublishRequest{}); return e },
		"raise": func() error {
			return r.h.RaiseAlert("bare", protocol.AlertRequest{Key: "k", Severity: "info", Title: "t"})
		},
		"resolve":  func() error { return r.h.ResolveAlert("bare", protocol.ResolveRequest{Key: "k"}) },
		"snapshot": func() error { _, e := r.h.Snapshot("bare"); return e },
		"series":   func() error { _, e := r.h.Series("bare", protocol.SeriesRequest{Metric: "cpu"}); return e },
		"alerts":   func() error { _, e := r.h.ActiveAlerts("bare"); return e },
		"contain":  func() error { _, e := r.h.Containers("bare"); return e },
		"clogs":    func() error { _, e := r.h.ContainerLogs("bare", protocol.ContainerLogsRequest{Name: "a"}); return e },
		"fleet":    func() error { _, e := r.h.FleetNodes("bare"); return e },
		"history":  func() error { _, e := r.h.AlertHistory("bare", protocol.AlertHistoryRequest{}); return e },
	}
	for name, f := range calls {
		if err := f(); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.enable(t, "dockeronly", manifest.PermDockerRead)
	if _, err := r.h.ContainerLogs("dockeronly", protocol.ContainerLogsRequest{Name: "a"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("needs logs.read too: %v", err)
	}
	r.reg.Unregister("bare")
	if _, err := r.h.GetConfig("bare"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("revoked: %v", err)
	}
	r.enable(t, "logs", manifest.PermDockerRead, manifest.PermLogsRead)
	if _, err := r.h.ContainerLogs("logs", protocol.ContainerLogsRequest{Name: "a", Lines: 99999}); err != nil || r.core.lastLines != 2000 {
		t.Fatalf("lines %d %v", r.core.lastLines, err)
	}
	if _, err := r.h.FleetNodes("logs"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatal(err)
	}
	r.enable(t, "fleet", manifest.PermFleetRead)
	if _, err := r.h.FleetNodes("fleet"); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("not master: %v", err)
	}
}

func TestContainersMapsMonitoring(t *testing.T) {
	r := newHostRig(t)
	r.core.mon = core.MonitoringView{Containers: []core.MonitoringContainerView{{Name: "web", State: "running", CPUPct: 2, MemMiB: 10}}}
	r.enable(t, "d", manifest.PermDockerRead)
	cs, err := r.h.Containers("d")
	if err != nil || len(cs) != 1 || cs[0].Name != "web" || cs[0].CPUPct != 2 {
		t.Fatalf("%+v %v", cs, err)
	}
}

func TestSilentConnectionClosedAfterHelloTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the 10s hello timeout")
	}
	r := newHostRig(t)
	r.enableNoHello(t, "probe", manifest.PermMetricsRead)
	sock := filepath.Join(sockDir(t), "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { _ = control.ServeAuth(r.core, r.h, ln, r.tk) }()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(12 * time.Second))
	start := time.Now()
	_, err = bufio.NewReader(conn).ReadByte()
	if err == nil {
		t.Fatal("server sent data to a silent peer")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("connection still open after %v", time.Since(start))
	}
	if r.h.Connected("probe") {
		t.Fatal("silent peer marked connected")
	}
}

func TestNodeSeriesNeedsFleetRead(t *testing.T) {
	r := newHostRig(t)
	r.fleet = &fakeFleet{}
	r.nodes["n2"] = &fakeCore{}
	r.enable(t, "probe", manifest.PermMetricsRead)
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu", Node: "n2"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	r.enable(t, "fleety", manifest.PermFleetRead)
	if _, err := r.h.Series("fleety", protocol.SeriesRequest{Metric: "cpu", Node: "n2"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("needs metrics.read too: %v", err)
	}
}

func TestNodeSeriesReadsReplica(t *testing.T) {
	r := newHostRig(t)
	r.fleet = &fakeFleet{}
	n2 := &fakeCore{}
	r.nodes["n2"] = n2
	r.enable(t, "probe", manifest.PermMetricsRead, manifest.PermFleetRead)
	pts, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu", From: 5, Node: "n2"})
	if err != nil || len(pts) != 1 || pts[0].TS != 5 || n2.lastMetric != "cpu" || r.core.lastMetric != "" {
		t.Fatalf("%v %v remote=%q local=%q", pts, err, n2.lastMetric, r.core.lastMetric)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu", Node: protocol.SelfNodeID}); err != nil || r.core.lastMetric != "cpu" {
		t.Fatalf("self node reads locally: %v", err)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu", Node: "gone"}); !errors.Is(err, core.ErrNoSuchNode) {
		t.Fatalf("%v", err)
	}
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "plugin.probe.x", Node: "n2"}); err != nil || n2.lastMetric != "plugin.probe.x" {
		t.Fatalf("own namespace on a node: %v", err)
	}
}

func TestNodeSeriesNotMaster(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermMetricsRead, manifest.PermFleetRead)
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "cpu", Node: "n2"}); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("%v", err)
	}
}

func TestNodeSeriesRefusesOtherPluginNamespace(t *testing.T) {
	r := newHostRig(t)
	r.fleet = &fakeFleet{}
	r.nodes["n2"] = &fakeCore{}
	r.enable(t, "probe", manifest.PermMetricsRead, manifest.PermFleetRead)
	if _, err := r.h.Series("probe", protocol.SeriesRequest{Metric: "plugin.other.x", Node: "n2"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
}

func TestAlertHistoryNeedsAlertsRead(t *testing.T) {
	r := newHostRig(t)
	r.core.history = []protocol.AlertRecord{{Key: "cpu", Time: 50}}
	r.enable(t, "bare", manifest.PermMetricsRead)
	if _, err := r.h.AlertHistory("bare", protocol.AlertHistoryRequest{}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	r.enable(t, "digest", manifest.PermAlertsRead)
	got, err := r.h.AlertHistory("digest", protocol.AlertHistoryRequest{From: 10})
	if err != nil || len(got) != 1 || got[0].Key != "cpu" || r.core.histSince != 10 {
		t.Fatalf("%+v %v since=%d", got, err, r.core.histSince)
	}
}

func TestAlertHistoryLimitCapped(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "digest", manifest.PermAlertsRead)
	for _, tc := range []struct{ in, want int }{{0, 500}, {-3, 500}, {40, 40}, {99999, 1000}} {
		if _, err := r.h.AlertHistory("digest", protocol.AlertHistoryRequest{Limit: tc.in}); err != nil || r.core.histLimit != tc.want {
			t.Fatalf("limit %d: got %d want %d (%v)", tc.in, r.core.histLimit, tc.want, err)
		}
	}
}

func TestAlertHistoryHonoursTo(t *testing.T) {
	r := newHostRig(t)
	r.core.history = []protocol.AlertRecord{{Key: "a", Time: 90}, {Key: "b", Time: 50}, {Key: "c", Time: 20}}
	r.enable(t, "digest", manifest.PermAlertsRead)
	got, err := r.h.AlertHistory("digest", protocol.AlertHistoryRequest{From: 10, To: 60, Limit: 1})
	if err != nil || len(got) != 1 || got[0].Key != "b" {
		t.Fatalf("%+v %v", got, err)
	}
}
