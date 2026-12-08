package pluginhost

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func sessionService(t *testing.T) (*Service, plugin.Installed, string) {
	t.Helper()
	var out []AlertOut
	inv := newFakeInv()
	ip := enabledPlugin("probe", plugin.PermMetricsPublish)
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
	pub := plugin.PublishRequest{Metrics: map[string]float64{"a": 1}}
	if r := c.call(t, plugin.MethodPublishSeries, pub); r.OK || !strings.Contains(r.Error, "has not completed hello") {
		t.Fatalf("before hello: %+v", r)
	}
	if r := c.call(t, plugin.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	if r := c.call(t, plugin.MethodPublishSeries, pub); !r.OK {
		t.Fatalf("after hello: %+v", r)
	}
}

func TestHelloResetBeforeEverySpawn(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", plugin.PermMetricsRead)
	if _, err := r.h.Snapshot("probe"); errors.Is(err, plugin.ErrPermissionDenied) {
		t.Fatal(err)
	}
	r.h.ResetHello("probe")
	if _, err := r.h.Snapshot("probe"); !errors.Is(err, plugin.ErrPermissionDenied) || !strings.Contains(err.Error(), "has not completed hello") {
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
	if r := old.call(t, plugin.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	newTok, err := s.Register("probe", ip.Granted, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = old.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	old.n++
	_ = plugin.WriteFrame(old.conn, plugin.Request{ID: old.n, Method: plugin.MethodPublishSeries, Params: []byte(`{"metrics":{"a":1}}`)})
	var resp plugin.Response
	if err := plugin.ReadFrame(old.r, &resp); err == nil {
		t.Fatalf("old connection still served: %+v", resp)
	}
	if s.Registrar.Helloed("probe") {
		t.Fatal("new registration inherited the old hello")
	}
	cur, errMsg := dialHost(t, s.HostSocket(), newTok)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if r := cur.call(t, plugin.MethodPublishSeries, plugin.PublishRequest{Metrics: map[string]float64{"a": 1}}); r.OK {
		t.Fatalf("new registration served before its own hello: %+v", r)
	}
}

func TestStaleSessionHelloDoesNotMarkNewRegistration(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe", plugin.PermMetricsRead))
	oldTok, _ := r.reg.Register("probe", []plugin.Permission{plugin.PermMetricsRead}, false)
	newTok, _ := r.reg.Register("probe", []plugin.Permission{plugin.PermMetricsRead}, false)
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
	r.inv.add(enabledPlugin("probe", plugin.PermMetricsRead))
	tok, _ := r.reg.Register("probe", []plugin.Permission{plugin.PermMetricsRead}, false)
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
	if !errors.Is(err, plugin.ErrIncompatible) {
		t.Fatalf("identity error must wrap ErrIncompatible: %v", err)
	}
	if r.reg.Helloed("probe") || r.h.Connected("probe") {
		t.Fatal("failed hello kept the earlier success")
	}
	if _, err := r.h.Snapshot("probe"); !errors.Is(err, plugin.ErrPermissionDenied) {
		t.Fatalf("methods still allowed: %v", err)
	}
	if !errors.Is(r.h.HelloRefusal("probe"), plugin.ErrIncompatible) {
		t.Fatalf("refusal not recorded: %v", r.h.HelloRefusal("probe"))
	}
	_ = oldTok
}

func TestOldSDKHelloRefusalIsMarked(t *testing.T) {
	r := newHostRig(t)
	r.inv.add(enabledPlugin("probe"))
	_, _ = r.reg.Register("probe", nil, false)
	_, err := r.h.Hello("probe", plugin.HelloRequest{HostAPI: "1.0"})
	if !errors.Is(err, plugin.ErrOldSDK) || !errors.Is(err, plugin.ErrIncompatible) {
		t.Fatalf("%v", err)
	}
	if !errors.Is(r.h.HelloRefusal("probe"), plugin.ErrOldSDK) {
		t.Fatal("refusal not recorded")
	}
}

func TestCallerRefusesUntilHello(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", plugin.PermMetricsRead)
	c := NewCaller(func() plugin.Inventory { return r.inv })
	c.helloed = r.reg.Helloed
	err := c.Call(context.Background(), "probe", "Plugin.Deliver", struct{}{}, nil, time.Second)
	if !errors.Is(err, plugin.ErrNotRunning) || !strings.Contains(err.Error(), "has not completed hello") {
		t.Fatalf("%v", err)
	}
}
