package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type rawHostConn struct {
	conn net.Conn
	r    *bufio.Reader
	n    int
}

func dialHost(t *testing.T, sock, token string) (*rawHostConn, string) {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &rawHostConn{conn: conn, r: bufio.NewReader(conn)}
	if err := protocol.WriteFrame(conn, protocol.Hello{Hello: protocol.ControlHelloMagic, Version: protocol.ControlProtocolVersion, Token: token}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var resp struct {
		Hello string `json:"hello"`
		Error string `json:"error"`
	}
	if err := protocol.ReadFrame(c.r, &resp); err != nil {
		t.Fatal(err)
	}
	return c, resp.Error
}

func (c *rawHostConn) call(t *testing.T, method string, params any) protocol.Response {
	t.Helper()
	c.n++
	raw, _ := json.Marshal(params)
	if err := protocol.WriteFrame(c.conn, protocol.Request{ID: c.n, Method: method, Params: raw}); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := protocol.ReadFrame(c.r, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func newService(t *testing.T, inv *fakeInv, out *[]AlertOut) *Service {
	t.Helper()
	s, err := NewService(ServiceDeps{
		StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return inv }, Core: &fakeCore{},
		NodeID: "n1", CoreVersion: "v1",
		Submit:  func(int64, map[string]float64) bool { return true },
		Deliver: func(a AlertOut) { *out = append(*out, a) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestServiceListenSocketModes(t *testing.T) {
	var out []AlertOut
	s := newService(t, newFakeInv(), &out)
	dir := filepath.Join(sockDir(t), "run")
	if err := s.Listen(dir); err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil || di.Mode().Perm() != 0o750 {
		t.Fatalf("dir %v %v", di, err)
	}
	si, err := os.Stat(filepath.Join(dir, "host.sock"))
	if err != nil || si.Mode().Perm() != 0o660 || si.Mode()&os.ModeSocket == 0 {
		t.Fatalf("sock %v %v", si, err)
	}
	if s.HostSocket() != filepath.Join(dir, "host.sock") {
		t.Fatalf("HostSocket %q", s.HostSocket())
	}
	if err := s.Listen(dir); err != nil {
		t.Fatalf("relisten over stale socket: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServiceRejectsFullAccessTokenOnHostSocket(t *testing.T) {
	var out []AlertOut
	inv := newFakeInv()
	ip := enabledPlugin("probe", manifest.PermMetricsPublish)
	probeManifest := ip.Manifest
	inv.add(ip)
	s := newService(t, inv, &out)
	dir := sockDir(t)
	if err := s.Listen(dir); err != nil {
		t.Fatal(err)
	}
	sock := s.HostSocket()
	if _, errMsg := dialHost(t, sock, "launch-full-access-token"); errMsg == "" {
		t.Fatal("arbitrary token accepted")
	}
	tok, err := s.Register("probe", []manifest.Permission{manifest.PermMetricsPublish}, false)
	if err != nil {
		t.Fatal(err)
	}
	c, errMsg := dialHost(t, sock, tok)
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	if r := c.call(t, protocol.MethodHello, identityReq(t, probeManifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	if r := c.call(t, protocol.MethodPublishSeries, protocol.PublishRequest{Metrics: map[string]float64{"a": 1}}); !r.OK {
		t.Fatalf("publish: %+v", r)
	}
	for _, m := range []string{"Snapshot", "Plugins.List", "Plugin.Snapshot", "ApplyConfig"} {
		if r := c.call(t, m, struct{}{}); r.OK {
			t.Errorf("%s allowed on plugin token", m)
		}
	}
	h := s.Health("probe")
	if !h.Connected || h.SeriesCount != 1 {
		t.Fatalf("health %+v", h)
	}
	s.Unregister("probe")
	if _, errMsg := dialHost(t, sock, tok); errMsg == "" {
		t.Fatal("token valid after Unregister")
	}
	if s.Health("probe").Connected {
		t.Fatal("still connected after Unregister")
	}
}

func TestServiceRegistryFacade(t *testing.T) {
	var out []AlertOut
	inv := newFakeInv()
	inv.add(enabledPlugin("probe", manifest.PermAlertsRaise))
	s := newService(t, inv, &out)
	if err := s.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "k", Severity: "warning", Title: "t"}); err == nil {
		t.Fatal("raise without registration should be denied")
	}
	_, _ = s.Register("probe", []manifest.Permission{manifest.PermAlertsRaise}, false)
	s.Registrar.MarkHello("probe", "")
	if err := s.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "k", Severity: "warning", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if len(s.Alerts.Active()) != 1 || len(out) != 1 {
		t.Fatalf("active=%d out=%d", len(s.Alerts.Active()), len(out))
	}
	s.ResolveAll("probe", "disabled")
	if len(s.Alerts.Active()) != 0 || len(out) != 2 || out[1].Kind != "recover" {
		t.Fatalf("%+v", out)
	}
	if fe, err := s.ValidateConfig("probe", nil); err == nil || fe != nil {
		t.Fatalf("validate without endpoint: %v %v", fe, err)
	}
	s.NotifyConfig("probe", protocol.ConfigResponse{Revision: 1})
	s.Unregister("probe")
}

func TestBroadcastOnlyToHolders(t *testing.T) {
	svc, err := NewService(ServiceDeps{StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return newFakeInv() }, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	for id, g := range map[string][]manifest.Permission{"has": {manifest.PermDockerRead}, "lacks": {manifest.PermMetricsRead}} {
		if _, err := svc.Register(id, g, false); err != nil {
			t.Fatal(err)
		}
		svc.Registrar.MarkHello(id, "")
	}
	got := map[string]string{}
	svc.notice = func(id string, n protocol.EventNotice) { got[id] = n.Kind }
	svc.Broadcast("container.action", manifest.PermDockerRead, map[string]string{"a": "b"})
	if len(got) != 1 || got["has"] != "container.action" {
		t.Fatalf("%v", got)
	}
	svc.Registrar.ClearHello("has", "")
	svc.Broadcast("container.action", manifest.PermDockerRead, nil)
	if len(got) != 1 {
		t.Fatal("broadcast reached a plugin that has not said hello")
	}
	svc.Broadcast("x", "", nil)
	if len(got) != 1 {
		t.Fatal("ungated event broadcast")
	}
}

func TestUnregisterDropsTickets(t *testing.T) {
	inv := newFakeInv()
	inv.add(plugin.Installed{ID: "p", State: plugin.StateEnabled, GrantedScope: manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermSystemdControl: {Verbs: []string{"restart"}, Targets: []string{"all"}}}}})
	svc, err := NewService(ServiceDeps{StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return inv },
		Audit: func(plugin.AuditEntry) error { return nil }, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := svc.Actions.Mint(Ticket{Plugin: "p", Perm: manifest.PermSystemdControl, Verb: "restart", Target: "nginx.service", User: "a"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Unregister("p")
	c := Call{Plugin: "p", Perm: manifest.PermSystemdControl, Verb: "restart", Target: "nginx.service", Kind: KindUnit, Ticket: tk}
	if _, err := svc.Actions.Begin(c); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("got %v", err)
	}
}

func TestServiceOwnReachesActions(t *testing.T) {
	inv := newFakeInv()
	inv.add(plugin.Installed{ID: "p", State: plugin.StateEnabled, GrantedScope: dockerScope(false, "all")})
	begin := func(own func() Own, id string) error {
		s, err := NewService(ServiceDeps{StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return inv }, Core: &fakeCore{},
			Own: own, Audit: func(plugin.AuditEntry) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		c := Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web", ID: id, HostnamePath: hostnameOf(id), Kind: KindContainer}
		if c.Ticket, err = s.Actions.Mint(Ticket{Plugin: "p", Perm: c.Perm, Verb: c.Verb, Target: c.Target, User: "alice"}); err != nil {
			t.Fatal(err)
		}
		r, err := s.Actions.Begin(c)
		if err == nil {
			r.End(nil)
		}
		return err
	}
	mine := func() Own { return Own{ContainerID: cid("abc")} }
	if err := begin(mine, cid("abc")); err == nil || !strings.Contains(err.Error(), "is Trinetra's own container") {
		t.Fatalf("own container: %v", err)
	}
	if err := begin(mine, cid("def")); err != nil {
		t.Fatalf("other container: %v", err)
	}
	if err := begin(func() Own { return Own{} }, cid("def")); err != nil {
		t.Fatalf("bare host: %v", err)
	}
	if err := begin(nil, cid("def")); err == nil || !strings.Contains(err.Error(), "cannot identify") {
		t.Fatalf("no Own given: %v", err)
	}
}

func TestServiceContainerDetailsReachHost(t *testing.T) {
	inv := newFakeInv()
	fc := &fakeCore{mon: core.MonitoringView{Containers: []core.MonitoringContainerView{{Name: "web"}}}}
	s, err := NewService(ServiceDeps{StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return inv }, Core: fc,
		ContainerDetails: func(context.Context) ([]ContainerDetail, error) {
			return []ContainerDetail{{Name: "web", Image: "nginx"}}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p := enabledPlugin("d", manifest.PermDockerRead)
	inv.add(p)
	if _, err := s.Registrar.Register("d", []manifest.Permission{manifest.PermDockerRead}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Host.Hello("d", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	cs, err := s.Host.Containers("d")
	if err != nil || len(cs) != 1 || cs[0].Image != "nginx" {
		t.Fatalf("%+v %v", cs, err)
	}
}
