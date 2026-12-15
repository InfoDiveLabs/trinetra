package pluginhost

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func sessionService(t *testing.T) (*Service, plugin.Installed, string) {
	t.Helper()
	var out []AlertOut
	inv := newFakeInv()
	ip := enabledPlugin("probe", manifest.PermMetricsPublish)
	inv.add(ip)
	s := newService(t, inv, &out)
	if err := s.Listen(sockDir(t)); err != nil {
		t.Fatal(err)
	}
	tok, err := s.Register("probe", ip.Granted, false)
	if err != nil {
		t.Fatal(err)
	}
	return s, ip, tok
}

func TestControlConnRefusesMethodsBeforeHello(t *testing.T) {
	s, ip, tok := sessionService(t)
	c, errMsg := dialHost(t, s.HostSocket(), tok)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	pub := protocol.PublishRequest{Metrics: map[string]float64{"a": 1}}
	if r := c.call(t, protocol.MethodPublishSeries, pub); r.OK || !strings.Contains(r.Error, "has not completed hello") {
		t.Fatalf("before hello: %+v", r)
	}
	if r := c.call(t, protocol.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	if r := c.call(t, protocol.MethodPublishSeries, pub); !r.OK {
		t.Fatalf("after hello: %+v", r)
	}
}

func TestHelloResetBeforeEverySpawn(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermMetricsRead)
	if _, err := r.h.Snapshot("probe"); errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatal(err)
	}
	r.h.ResetHello("probe")
	if _, err := r.h.Snapshot("probe"); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "has not completed hello") {
		t.Fatalf("after restart: %v", err)
	}
	if r.h.Connected("probe") {
		t.Fatal("still connected after reset")
	}
	p, _ := r.inv.Get("probe")
	if _, err := r.h.Hello("probe", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Snapshot("probe"); err != nil {
		t.Fatalf("after new hello: %v", err)
	}
}

func TestOldTokenConnectionDroppedAfterReregister(t *testing.T) {
	s, ip, oldTok := sessionService(t)
	old, errMsg := dialHost(t, s.HostSocket(), oldTok)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if r := old.call(t, protocol.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	newTok, err := s.Register("probe", ip.Granted, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = old.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	old.n++
	_ = protocol.WriteFrame(old.conn, protocol.Request{ID: old.n, Method: protocol.MethodPublishSeries, Params: []byte(`{"metrics":{"a":1}}`)})
	var resp protocol.Response
	if err := protocol.ReadFrame(old.r, &resp); err == nil {
		t.Fatalf("old connection still served: %+v", resp)
	}
	if s.Registrar.Helloed("probe") {
		t.Fatal("new registration inherited the old hello")
	}
	cur, errMsg := dialHost(t, s.HostSocket(), newTok)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if r := cur.call(t, protocol.MethodPublishSeries, protocol.PublishRequest{Metrics: map[string]float64{"a": 1}}); r.OK {
		t.Fatalf("new registration served before its own hello: %+v", r)
	}
}

func TestStaleSessionHelloDoesNotMarkNewRegistration(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe", manifest.PermMetricsRead))
	oldTok, _ := r.reg.Register("probe", []manifest.Permission{manifest.PermMetricsRead}, false)
	newTok, _ := r.reg.Register("probe", []manifest.Permission{manifest.PermMetricsRead}, false)
	p, _ := r.inv.Get("probe")
	req := identityReq(t, p.Manifest)
	req.Session = oldTok
	if _, err := r.h.Hello("probe", req); err == nil {
		t.Fatal("hello with a replaced session was accepted")
	}
	if r.reg.Helloed("probe") || r.h.Connected("probe") {
		t.Fatal("stale hello marked the new registration")
	}
	req.Session = newTok
	if _, err := r.h.Hello("probe", req); err != nil || !r.reg.Helloed("probe") {
		t.Fatalf("current session hello: %v", err)
	}
}

func TestFailedHelloClearsEarlierSuccess(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe", manifest.PermMetricsRead))
	tok, _ := r.reg.Register("probe", []manifest.Permission{manifest.PermMetricsRead}, false)
	oldTok := tok
	p, _ := r.inv.Get("probe")
	good := identityReq(t, p.Manifest)
	good.Session = tok
	if _, err := r.h.Hello("probe", good); err != nil {
		t.Fatal(err)
	}
	stale := good
	stale.Session = "not-the-token"
	stale.PluginVersion = "9.9.9"
	if _, err := r.h.Hello("probe", stale); err == nil {
		t.Fatal("bad hello accepted")
	}
	if !r.reg.Helloed("probe") {
		t.Fatal("a stale connection's failed hello knocked out the live plugin")
	}
	bad := good
	bad.PluginVersion = "9.9.9"
	_, err := r.h.Hello("probe", bad)
	if !errors.Is(err, protocol.ErrIncompatible) {
		t.Fatalf("identity error must wrap ErrIncompatible: %v", err)
	}
	if r.reg.Helloed("probe") || r.h.Connected("probe") {
		t.Fatal("failed hello kept the earlier success")
	}
	if _, err := r.h.Snapshot("probe"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("methods still allowed: %v", err)
	}
	if !errors.Is(r.h.HelloRefusal("probe"), protocol.ErrIncompatible) {
		t.Fatalf("refusal not recorded: %v", r.h.HelloRefusal("probe"))
	}
	_ = oldTok
}

func TestOldSDKHelloRefusalIsMarked(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe"))
	_, _ = r.reg.Register("probe", nil, false)
	_, err := r.h.Hello("probe", protocol.HelloRequest{HostAPI: "1.0"})
	if !errors.Is(err, protocol.ErrOldSDK) || !errors.Is(err, protocol.ErrIncompatible) {
		t.Fatalf("%v", err)
	}
	if !errors.Is(r.h.HelloRefusal("probe"), protocol.ErrOldSDK) {
		t.Fatal("refusal not recorded")
	}
}

func TestCallerRefusesUntilHello(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", manifest.PermMetricsRead)
	c := NewCaller(func() plugin.Inventory { return r.inv })
	c.helloed = r.reg.Helloed
	err := c.Call(context.Background(), "probe", "Plugin.Deliver", struct{}{}, nil, time.Second)
	if !errors.Is(err, protocol.ErrNotRunning) || !strings.Contains(err.Error(), "has not completed hello") {
		t.Fatalf("%v", err)
	}
}

func TestHelloRefusalClearedOnResetAndUnregister(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe"))
	s := &Service{Host: r.h, Registrar: r.reg, Series: r.h.d.Series, Logs: r.h.d.Logs, Caller: NewCaller(nil)}
	refuse := func() {
		t.Helper()
		_, _ = r.reg.Register("probe", nil, false)
		if _, err := r.h.Hello("probe", protocol.HelloRequest{HostAPI: "1.0"}); !errors.Is(err, protocol.ErrOldSDK) {
			t.Fatal(err)
		}
	}
	refuse()
	s.ResetHello("probe")
	if err := r.h.HelloRefusal("probe"); err != nil {
		t.Fatalf("a new run starts without the last run's refusal: %v", err)
	}
	refuse()
	s.Unregister("probe")
	if err := r.h.HelloRefusal("probe"); err != nil {
		t.Fatalf("unregister keeps the refusal: %v", err)
	}
}

func TestForgetDropsPerPluginState(t *testing.T) {
	r := newHostRig(t)
	reports := NewReports(func(AlertOut) {}, time.Now)
	r.h.d.Reports = reports
	s := &Service{Host: r.h, Registrar: r.reg, Series: r.h.d.Series, Logs: r.h.d.Logs, Caller: NewCaller(nil)}
	now := time.Now()
	r.h.ping.reserve("probe", 1, 10, now)
	r.h.logRead.call("probe", now)
	r.h.logRead.charge("probe", 10, now)
	r.h.mu.Lock()
	r.h.refusals["probe"] = protocol.ErrOldSDK
	r.h.mu.Unlock()
	reports.sent["probe"] = []time.Time{now}
	_ = r.h.d.Logs.SetStatus("probe", protocol.StatusReport{State: "ok"}, now.Unix())
	s.Forget("probe")
	if len(r.h.ping.bursts["probe"]) != 0 || len(r.h.logRead.calls["probe"]) != 0 || len(r.h.logRead.bytes["probe"]) != 0 ||
		r.h.HelloRefusal("probe") != nil || len(reports.sent["probe"]) != 0 {
		t.Fatal("Forget kept per-plugin state")
	}
	if _, at := r.h.d.Logs.Status("probe"); at != 0 {
		t.Fatal("Forget kept per-plugin state")
	}
}

func TestAlertHistoryWithToIsRateLimited(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermAlertsRead)
	req := protocol.AlertHistoryRequest{To: time.Now().Unix()}
	for i := 0; i < protocol.LogCallsPerMinute; i++ {
		if _, err := r.h.AlertHistory("probe", req); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := r.h.AlertHistory("probe", req); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("a bounded history read past the read budget: %v", err)
	}
}
