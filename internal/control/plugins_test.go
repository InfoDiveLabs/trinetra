package control

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeManager struct {
	mu        sync.Mutex
	calls     map[string]any
	setCfgErr error
}

func (m *fakeManager) rec(name string, v any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == nil {
		m.calls = map[string]any{}
	}
	m.calls[name] = v
}

type idArgs struct{ ID, Actor, Via string }

func (m *fakeManager) List() ([]plugin.Status, error) { m.rec("List", nil); return nil, nil }
func (m *fakeManager) Get(id string) (plugin.Status, error) {
	m.rec("Get", id)
	return plugin.Status{Installed: plugin.Installed{ID: id}}, nil
}
func (m *fakeManager) Install(r plugin.InstallRequest) (plugin.InstallResult, error) {
	m.rec("Install", r)
	return plugin.InstallResult{ID: "x"}, nil
}
func (m *fakeManager) Enable(r plugin.EnableRequest) error { m.rec("Enable", r); return nil }
func (m *fakeManager) SetTargets(r plugin.SetTargetsRequest) error {
	m.rec("SetTargets", r)
	return nil
}
func (m *fakeManager) Disable(id, a, v string) error   { m.rec("Disable", idArgs{id, a, v}); return nil }
func (m *fakeManager) Bind(r plugin.BindRequest) error { m.rec("Bind", r); return nil }
func (m *fakeManager) Plan(ref string) (plugin.InstallPlan, error) {
	m.rec("Plan", ref)
	return plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "x"}}}, nil
}
func (m *fakeManager) RemoveForce(id, a, v string) ([]string, error) {
	m.rec("RemoveForce", idArgs{id, a, v})
	return []string{"slo"}, nil
}
func (m *fakeManager) Remove(id, a, v string) error { m.rec("Remove", idArgs{id, a, v}); return nil }
func (m *fakeManager) Update(r plugin.UpdateRequest) ([]plugin.UpdateResult, error) {
	m.rec("Update", r)
	return nil, nil
}
func (m *fakeManager) SetConfig(r plugin.SetConfigRequest) error {
	m.rec("SetConfig", r)
	return m.setCfgErr
}
func (m *fakeManager) Config(id string) (plugin.RedactedConfig, error) {
	m.rec("Config", id)
	return plugin.RedactedConfig{Revision: 4}, nil
}
func (m *fakeManager) File(id, name string) (manifest.FileDecl, []byte, error) {
	m.rec("File", [2]string{id, name})
	return manifest.FileDecl{Name: name, ContentType: "text/plain"}, []byte("data"), nil
}
func (m *fakeManager) PackageFile(id string) (plugin.PackageInfo, error) {
	m.rec("PackageFile", id)
	return plugin.PackageInfo{ID: id}, nil
}
func (m *fakeManager) DevAttach(r plugin.DevRequest) (plugin.DevSession, error) {
	m.rec("DevAttach", r)
	return plugin.DevSession{ID: "d"}, nil
}
func (m *fakeManager) DevDetach(id string) error { m.rec("DevDetach", id); return nil }
func (m *fakeManager) Catalog(refresh bool) (plugin.Catalog, error) {
	m.rec("Catalog", refresh)
	return plugin.Catalog{Serial: 1}, nil
}
func (m *fakeManager) Slots(node string, s manifest.Slot) ([]plugin.SlotOffer, error) {
	m.rec("Slots", [2]string{node, string(s)})
	return []plugin.SlotOffer{{PluginID: "p"}}, nil
}
func (m *fakeManager) RenderSlot(r plugin.UIRequest) (protocol.RenderResult, error) {
	m.rec("RenderSlot", r)
	return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetText}}}, nil
}
func (m *fakeManager) InvokeAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	m.rec("InvokeAction", r)
	return protocol.ActionResult{OK: true}, nil
}
func (m *fakeManager) ActionRefusal(r plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
	m.rec("ActionRefusal", r)
	return plugin.ActionRefusalResult{Reason: "r", NeverStarted: true}, nil
}
func (m *fakeManager) RowHooks(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	m.rec("RowHooks", r)
	return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"web": {{PluginID: "demo", ActionID: "stop", Ticketed: true}}}}, nil
}
func (m *fakeManager) StatTiles(node string, role manifest.Role) ([]plugin.StatTile, error) {
	m.rec("StatTiles", [2]string{node, string(role)})
	return []plugin.StatTile{{PluginID: "demo", SlotID: "n", Title: "Down", Stat: protocol.StatWidget{Value: "3"}}}, nil
}
func (m *fakeManager) Push(r plugin.PushRequest) (plugin.PushResult, error) {
	m.rec("Push", r)
	return plugin.PushResult{}, nil
}
func (m *fakeManager) NodeStates(id string) ([]plugin.NodeState, error) {
	m.rec("NodeStates", id)
	return nil, nil
}

var _ plugin.Manager = (*fakeManager)(nil)

type providerAPI struct {
	*fakeAPI
	mgr plugin.Manager
}

func (p providerAPI) Plugins() plugin.Manager { return p.mgr }

type countListener struct {
	net.Listener
	accepts atomic.Int32
}

func (l *countListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return c, err
}

func serveForTest(t *testing.T, api core.API) (string, *countListener) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sw-pl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	cl := &countListener{Listener: ln}
	go func() { _ = Serve(api, cl, "tok") }()
	t.Cleanup(func() { ln.Close() })
	return path, cl
}

func TestPluginsDispatchRoundTrip(t *testing.T) {
	mgr := &fakeManager{}
	path, _ := serveForTest(t, providerAPI{&fakeAPI{}, mgr})
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := c.Plugins()

	inst := plugin.InstallRequest{Ref: "demo@1.0.0", Actor: "a", Via: "cli", ExpectSHA256: "ff", RequireVerified: true,
		Consent: &plugin.ConsentRecord{Actor: "a", Permissions: []manifest.Permission{manifest.PermMetricsRead}}}
	en := plugin.EnableRequest{ID: "demo", Actor: "a", Via: "web", Accepted: []manifest.Permission{manifest.PermNetOutbound}, AcknowledgedRisk: true, Pending: true}
	up := plugin.UpdateRequest{ID: "demo", Actor: "a", Via: "cli"}
	sc := plugin.SetConfigRequest{ID: "demo", Values: map[string]string{"k": "v"}, Unset: []string{"z"}, Actor: "a", Via: "web"}
	dev := plugin.DevRequest{Dir: "/tmp/x", Actor: "a"}
	ui := plugin.UIRequest{PluginID: "demo", Node: "n1", Request: protocol.SlotRequest{Slot: manifest.SlotNavPage, SlotID: "main",
		Context: protocol.SlotContext{Container: "c"}, User: protocol.UserContext{Name: "u", Role: manifest.RoleAdmin}}}
	act := protocol.UIActionRequest{PluginID: "demo", Request: protocol.ActionRequest{Action: "go", Params: map[string]string{"a": "b"}, Confirmed: true}}
	refReq := plugin.ActionRefusalRequest{PluginID: "demo", Node: "n1", Action: "start", Container: "c", Params: map[string]string{"a": "b"}}
	hooksReq := plugin.RowHooksRequest{Node: "n1", Object: "container", Rows: []protocol.RowRef{{Key: "web", State: "running"}}, Role: manifest.RoleAdmin}
	st := plugin.SetTargetsRequest{ID: "demo", Targets: map[manifest.Permission][]string{"docker.control": {"web-*"}}, Actor: "a", Via: "cli"}
	bind := plugin.BindRequest{Consumer: "slo", Capability: "checks@1", Provider: "uptime", Actor: "a", Via: "cli"}
	push := plugin.PushRequest{ID: "demo", Nodes: []string{"a", "b"}, Tag: "t", Actor: "a", Via: "cli", Remove: true, AcknowledgedRisk: true}

	steps := []struct {
		method string
		call   func() error
		want   any
	}{
		{"List", func() error { _, e := p.List(); return e }, nil},
		{"Get", func() error { _, e := p.Get("demo"); return e }, "demo"},
		{"Install", func() error { _, e := p.Install(inst); return e }, inst},
		{"Enable", func() error { return p.Enable(en) }, en},
		{"SetTargets", func() error { return p.SetTargets(st) }, st},
		{"Disable", func() error { return p.Disable("demo", "a", "cli") }, idArgs{"demo", "a", "cli"}},
		{"Remove", func() error { return p.Remove("demo", "a", "cli") }, idArgs{"demo", "a", "cli"}},
		{"Update", func() error { _, e := p.Update(up); return e }, up},
		{"SetConfig", func() error { return p.SetConfig(sc) }, sc},
		{"Config", func() error { _, e := p.Config("demo"); return e }, "demo"},
		{"File", func() error {
			d, b, e := p.File("demo", "f.txt")
			if e == nil && (d.Name != "f.txt" || string(b) != "data") {
				t.Errorf("File result %+v %q", d, b)
			}
			return e
		}, [2]string{"demo", "f.txt"}},
		{"PackageFile", func() error { _, e := p.PackageFile("demo"); return e }, "demo"},
		{"DevAttach", func() error { _, e := p.DevAttach(dev); return e }, dev},
		{"DevDetach", func() error { return p.DevDetach("demo") }, "demo"},
		{"Slots", func() error { _, e := p.Slots("n1", manifest.SlotNavPage); return e }, [2]string{"n1", "nav.page"}},
		{"RenderSlot", func() error { _, e := p.RenderSlot(ui); return e }, ui},
		{"InvokeAction", func() error { _, e := p.InvokeAction(act); return e }, act},
		{"ActionRefusal", func() error {
			g, e := p.ActionRefusal(refReq)
			if e == nil && (g.Reason != "r" || !g.NeverStarted) {
				t.Errorf("ActionRefusal result %+v", g)
			}
			return e
		}, refReq},
		{"RowHooks", func() error { _, e := p.RowHooks(hooksReq); return e }, hooksReq},
		{"StatTiles", func() error {
			g, e := p.StatTiles("n1", manifest.RoleViewer)
			if e == nil && (len(g) != 1 || g[0].Stat.Value != "3") {
				t.Errorf("StatTiles result %+v", g)
			}
			return e
		}, [2]string{"n1", "viewer"}},
		{"Catalog", func() error { _, e := p.Catalog(true); return e }, true},
		{"Push", func() error { _, e := p.Push(push); return e }, push},
		{"NodeStates", func() error { _, e := p.NodeStates("demo"); return e }, "demo"},
		{"Bind", func() error { return p.Bind(bind) }, bind},
		{"Plan", func() error {
			pl, e := p.Plan("slo")
			if e == nil && (len(pl.Steps) != 1 || pl.Steps[0].ID != "x") {
				t.Errorf("Plan result %+v", pl)
			}
			return e
		}, "slo"},
		{"RemoveForce", func() error {
			d, e := p.RemoveForce("up", "a", "cli")
			if e == nil && (len(d) != 1 || d[0] != "slo") {
				t.Errorf("RemoveForce result %v", d)
			}
			return e
		}, idArgs{"up", "a", "cli"}},
	}
	if len(steps) != len(PluginsMethods) {
		t.Fatalf("%d steps for %d methods", len(steps), len(PluginsMethods))
	}
	for _, s := range steps {
		if err := s.call(); err != nil {
			t.Fatalf("%s: %v", s.method, err)
		}
		got := mgr.calls[s.method]
		if !reflect.DeepEqual(got, s.want) {
			t.Errorf("%s: manager saw %#v, want %#v", s.method, got, s.want)
		}
	}
}

func TestPluginsUnavailableWithoutProvider(t *testing.T) {
	path, _ := serveForTest(t, &fakeAPI{})
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Plugins().List(); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("List: %v", err)
	}
	if _, err := c.Plugins().RenderSlot(plugin.UIRequest{}); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("RenderSlot: %v", err)
	}
}

func TestPluginsUICallsUseSeparateConnections(t *testing.T) {
	mgr := &fakeManager{}
	path, ln := serveForTest(t, providerAPI{&fakeAPI{}, mgr})
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	base := ln.accepts.Load()
	p := c.Plugins()
	for i := 0; i < 3; i++ {
		if _, err := p.RenderSlot(plugin.UIRequest{PluginID: "demo"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := ln.accepts.Load() - base; got != 3 {
		t.Fatalf("3 RenderSlot calls opened %d connections", got)
	}
	if _, err := p.List(); err != nil {
		t.Fatal(err)
	}
	if got := ln.accepts.Load() - base; got != 3 {
		t.Fatalf("List opened a new connection (%d)", got)
	}
}

func TestSetConfigFieldErrorsCrossTheSocket(t *testing.T) {
	want := manifest.FieldErrors{"own_repo": "does not match the expected format", "b": "x; y: z"}
	path, _ := serveForTest(t, providerAPI{&fakeAPI{}, &fakeManager{setCfgErr: want}})
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Plugins().SetConfig(plugin.SetConfigRequest{ID: "demo"})
	var fe manifest.FieldErrors
	if !errors.As(err, &fe) || len(fe) != 2 || fe["own_repo"] != want["own_repo"] || fe["b"] != want["b"] {
		t.Fatalf("err %T %v", err, err)
	}
}
