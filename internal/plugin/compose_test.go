package plugin

import (
	"errors"
	"fmt"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeUI struct {
	rendered, acted, slots, refused, hooked []string
	hookRows                                []int
	stats                                   []string
}

func (f *fakeUI) Slots(manifest.Slot) ([]SlotOffer, error) {
	f.slots = append(f.slots, "local")
	return nil, nil
}
func (f *fakeUI) RenderSlot(r UIRequest) (protocol.RenderResult, error) {
	f.rendered = append(f.rendered, r.Node)
	return protocol.RenderResult{}, nil
}
func (f *fakeUI) ActionRefusal(r ActionRefusalRequest) (ActionRefusalResult, error) {
	f.refused = append(f.refused, "local")
	return ActionRefusalResult{Reason: "local"}, nil
}
func (f *fakeUI) RowHooks(r RowHooksRequest) (RowHooksResult, error) {
	f.hooked = append(f.hooked, "local")
	f.hookRows = append(f.hookRows, len(r.Rows))
	return hooksFor(r), nil
}
func (f *fakeUI) StatTiles(role manifest.Role) ([]StatTile, error) {
	f.stats = append(f.stats, "local:"+string(role))
	return []StatTile{{PluginID: "local"}}, nil
}
func (f *fakeUI) InvokeAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	f.acted = append(f.acted, r.Node)
	return protocol.ActionResult{}, nil
}

type fakeFleet struct {
	rendered, acted, slots, refused, hooked []string
	hookRows                                []int
	stats                                   []string
}

func (f *fakeFleet) Push(PushRequest) (PushResult, error)   { return PushResult{}, nil }
func (f *fakeFleet) NodeStates(string) ([]NodeState, error) { return nil, nil }
func (f *fakeFleet) RelaySlots(n string, _ manifest.Slot) ([]SlotOffer, error) {
	f.slots = append(f.slots, n)
	return nil, nil
}
func (f *fakeFleet) RelayRender(r UIRequest) (protocol.RenderResult, error) {
	f.rendered = append(f.rendered, r.Node)
	return protocol.RenderResult{}, nil
}
func (f *fakeFleet) RelayRefusal(r ActionRefusalRequest) (ActionRefusalResult, error) {
	f.refused = append(f.refused, r.Node)
	return ActionRefusalResult{}, nil
}
func (f *fakeFleet) RelayRowHooks(r RowHooksRequest) (RowHooksResult, error) {
	f.hooked = append(f.hooked, r.Node)
	f.hookRows = append(f.hookRows, len(r.Rows))
	return hooksFor(r), nil
}
func (f *fakeFleet) RelayStatTiles(r StatTilesRequest) ([]StatTile, error) {
	f.stats = append(f.stats, r.Node+":"+string(r.Role))
	return []StatTile{{PluginID: "remote"}}, nil
}
func (f *fakeFleet) RelayAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	f.acted = append(f.acted, r.Node)
	return protocol.ActionResult{}, nil
}

func TestComposeNilPartsReturnUnavailable(t *testing.T) {
	m := Compose(nil, nil, nil, nil)
	calls := map[string]func() error{
		"List":            func() error { _, e := m.List(); return e },
		"Get":             func() error { _, e := m.Get("x"); return e },
		"Install":         func() error { _, e := m.Install(InstallRequest{}); return e },
		"Enable":          func() error { return m.Enable(EnableRequest{}) },
		"Disable":         func() error { return m.Disable("x", "a", "cli") },
		"Remove":          func() error { return m.Remove("x", "a", "cli") },
		"Update":          func() error { _, e := m.Update(UpdateRequest{}); return e },
		"SetConfig":       func() error { return m.SetConfig(SetConfigRequest{}) },
		"Config":          func() error { _, e := m.Config("x"); return e },
		"File":            func() error { _, _, e := m.File("x", "y"); return e },
		"PackageFile":     func() error { _, e := m.PackageFile("x"); return e },
		"DevAttach":       func() error { _, e := m.DevAttach(DevRequest{}); return e },
		"DevDetach":       func() error { return m.DevDetach("x") },
		"Catalog":         func() error { _, e := m.Catalog(false); return e },
		"Slots":           func() error { _, e := m.Slots("", manifest.SlotNavPage); return e },
		"SlotsRemote":     func() error { _, e := m.Slots("abc", manifest.SlotNavPage); return e },
		"RenderSlot":      func() error { _, e := m.RenderSlot(UIRequest{}); return e },
		"RenderRemote":    func() error { _, e := m.RenderSlot(UIRequest{Node: "abc"}); return e },
		"InvokeAction":    func() error { _, e := m.InvokeAction(protocol.UIActionRequest{}); return e },
		"ActionRemote":    func() error { _, e := m.InvokeAction(protocol.UIActionRequest{Node: "abc"}); return e },
		"Refusal":         func() error { _, e := m.ActionRefusal(ActionRefusalRequest{}); return e },
		"RefusalRemote":   func() error { _, e := m.ActionRefusal(ActionRefusalRequest{Node: "abc"}); return e },
		"RowHooks":        func() error { _, e := m.RowHooks(RowHooksRequest{}); return e },
		"RowHooksRemote":  func() error { _, e := m.RowHooks(RowHooksRequest{Node: "abc"}); return e },
		"StatTiles":       func() error { _, e := m.StatTiles("", manifest.RoleViewer); return e },
		"StatTilesRemote": func() error { _, e := m.StatTiles("abc", manifest.RoleViewer); return e },
		"Push":            func() error { _, e := m.Push(PushRequest{}); return e },
		"NodeStates":      func() error { _, e := m.NodeStates("x"); return e },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, protocol.ErrUnavailable) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestComposeRoutesRemoteNodeToFleet(t *testing.T) {
	ui, fl := &fakeUI{}, &fakeFleet{}
	m := Compose(nil, ui, nil, fl)
	for _, n := range []string{"", "self", "abc"} {
		if _, err := m.RenderSlot(UIRequest{Node: n}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.InvokeAction(protocol.UIActionRequest{Node: n}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Slots(n, manifest.SlotNavPage); err != nil {
			t.Fatal(err)
		}
		if _, err := m.ActionRefusal(ActionRefusalRequest{Node: n}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.RowHooks(RowHooksRequest{Node: n}); err != nil {
			t.Fatal(err)
		}
	}
	if len(ui.hooked) != 2 || len(fl.hooked) != 1 || fl.hooked[0] != "abc" {
		t.Fatalf("row hooks routing: ui=%v fleet=%v", ui.hooked, fl.hooked)
	}
	for _, n := range []string{"", "self", "abc"} {
		if _, err := m.StatTiles(n, manifest.RoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	if len(ui.stats) != 2 || ui.stats[0] != "local:admin" || len(fl.stats) != 1 || fl.stats[0] != "abc:admin" {
		t.Fatalf("stat tiles routing: ui=%v fleet=%v", ui.stats, fl.stats)
	}
	if len(ui.refused) != 2 || len(fl.refused) != 1 || fl.refused[0] != "abc" {
		t.Fatalf("refusal routing: ui=%v fleet=%v", ui.refused, fl.refused)
	}
	if len(ui.rendered) != 2 || ui.rendered[0] != "" || ui.rendered[1] != "self" {
		t.Fatalf("ui render: %v", ui.rendered)
	}
	if len(ui.acted) != 2 || len(ui.slots) != 2 {
		t.Fatalf("ui acted=%v slots=%v", ui.acted, ui.slots)
	}
	if len(fl.rendered) != 1 || fl.rendered[0] != "abc" || len(fl.acted) != 1 || len(fl.slots) != 1 || fl.slots[0] != "abc" {
		t.Fatalf("fleet: %+v", fl)
	}
}

func TestIsLocalNode(t *testing.T) {
	if !IsLocalNode("") || !IsLocalNode("self") || IsLocalNode("x") {
		t.Fatal("IsLocalNode")
	}
}

func hooksFor(r RowHooksRequest) RowHooksResult {
	res := RowHooksResult{Actions: map[string][]RowAction{}}
	for _, row := range r.Rows {
		res.Actions[row.Key] = []RowAction{{PluginID: "p", ActionID: "a"}}
	}
	return res
}

func manyRows(n int) []protocol.RowRef {
	rows := make([]protocol.RowRef, n)
	for i := range rows {
		rows[i] = protocol.RowRef{Key: fmt.Sprintf("r%d", i)}
	}
	return rows
}

func TestRowHooksBatchesLargeTables(t *testing.T) {
	ui, fl := &fakeUI{}, &fakeFleet{}
	m := Compose(nil, ui, nil, fl)
	for _, node := range []string{"", "abc"} {
		res, err := m.RowHooks(RowHooksRequest{Node: node, Object: "container", Rows: manyRows(800), Role: manifest.RoleAdmin})
		if err != nil || len(res.Actions) != 800 {
			t.Fatalf("node %q: %d rows answered, %v", node, len(res.Actions), err)
		}
	}
	for _, got := range [][]int{ui.hookRows, fl.hookRows} {
		if len(got) != 2 || got[0] != 500 || got[1] != 300 {
			t.Fatalf("batches %v", got)
		}
	}
}

func TestRowHooksServicesAndProcessesAreBatchedToo(t *testing.T) {
	for _, obj := range []string{"service", "process"} {
		ui, fl := &fakeUI{}, &fakeFleet{}
		m := Compose(nil, ui, nil, fl)
		for _, node := range []string{"", "abc"} {
			if _, err := m.RowHooks(RowHooksRequest{Node: node, Object: obj, Rows: manyRows(800), Role: manifest.RoleAdmin}); err != nil {
				t.Fatalf("%s: %v", obj, err)
			}
		}
		if len(ui.hookRows) != 2 || ui.hookRows[1] != 300 || len(fl.hookRows) != 2 || fl.hookRows[0] != 500 {
			t.Fatalf("%s: batches ui=%v fleet=%v", obj, ui.hookRows, fl.hookRows)
		}
	}
}

func TestRowHooksErrorsUseLocalPlugins(t *testing.T) {
	ui, fl := &fakeUI{}, &fakeFleet{}
	m := Compose(nil, ui, nil, fl)
	if _, err := m.RowHooks(RowHooksRequest{Node: "abc", Object: "error", Rows: manyRows(2), Role: manifest.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	if len(ui.hooked) != 1 || len(fl.hooked) != 0 {
		t.Fatalf("ui=%v fleet=%v", ui.hooked, fl.hooked)
	}
}
