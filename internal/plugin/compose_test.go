package plugin

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	offers                                  []SlotOffer
	colReqs                                 []RowHooksRequest
	colFn                                   func(RowHooksRequest) (RowHooksResult, error)
	actFn                                   func(RowHooksRequest) (RowHooksResult, error)
	mu                                      sync.Mutex
}

func (f *fakeFleet) Push(PushRequest) (PushResult, error)   { return PushResult{}, nil }
func (f *fakeFleet) NodeStates(string) ([]NodeState, error) { return nil, nil }
func (f *fakeFleet) RelaySlots(n string, _ manifest.Slot) ([]SlotOffer, error) {
	f.slots = append(f.slots, n)
	return f.offers, nil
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
	if r.Part == PartColumns {
		f.mu.Lock()
		f.colReqs = append(f.colReqs, r)
		fn := f.colFn
		f.mu.Unlock()
		if fn != nil {
			return fn(r)
		}
		return RowHooksResult{}, nil
	}
	if f.actFn != nil {
		return f.actFn(r)
	}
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
		if len(ui.hookRows) != 2 || ui.hookRows[1] != 300 || len(fl.hookRows) != 0 {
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

func (f *fakeFleet) nCol() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.colReqs)
}

func header(plugin, slot string) RowColumn {
	return RowColumn{PluginID: plugin, PluginName: plugin, SlotID: slot, Title: "T " + slot}
}

func cellsFor(plugin, slot string, rows []protocol.RowRef) RowHooksResult {
	c := header(plugin, slot)
	c.Cells = map[string]protocol.Cell{}
	for _, row := range rows {
		c.Cells[row.Key] = protocol.Cell{Text: "v"}
	}
	return RowHooksResult{Columns: []RowColumn{c}}
}

func remoteReq(n int) RowHooksRequest {
	return RowHooksRequest{Node: "abc", Object: "container", Rows: manyRows(n), Role: manifest.RoleAdmin}
}

func TestRemoteColumnsComeFromCacheAndIsolatePlugins(t *testing.T) {
	fl := &fakeFleet{}
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		switch {
		case r.PluginID == "":
			return RowHooksResult{Columns: []RowColumn{header("big", "b"), header("ok", "o"), header("old", "x")}}, nil
		case len(r.Rows) > relayColumnRows:
			t.Errorf("%d rows in one column request", len(r.Rows))
		}
		switch r.PluginID {
		case "big":
			return RowHooksResult{}, fmt.Errorf("node n: %w", protocol.ErrTooLarge)
		case "old":
			return RowHooksResult{}, protocol.ErrUnavailable
		}
		return cellsFor("ok", "o", r.Rows), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	res, err := m.RowHooks(remoteReq(500))
	if err != nil || len(res.Actions) != 500 || len(res.Columns) != 0 {
		t.Fatalf("first read: %d actions, %d columns, %v", len(res.Actions), len(res.Columns), err)
	}
	m.rc.wait()
	res, err = m.RowHooks(remoteReq(500))
	if err != nil || len(res.Actions) != 500 {
		t.Fatalf("%d actions %v", len(res.Actions), err)
	}
	if len(res.Columns) != 2 || res.Columns[0].PluginID != "big" || !res.Columns[0].Failing || len(res.Columns[0].Cells) != 0 || res.Columns[0].Title != "T b" {
		t.Fatalf("%+v", res.Columns)
	}
	if c := res.Columns[1]; c.PluginID != "ok" || c.Failing || len(c.Cells) != 500 {
		t.Fatalf("ok column: failing=%v cells=%d", c.Failing, len(c.Cells))
	}
	n := fl.nCol()
	m.RowHooks(remoteReq(500))
	m.rc.wait()
	if fl.nCol() != n {
		t.Fatal("a fresh cache was refreshed")
	}
}

func TestRemoteColumnsCappedAtFour(t *testing.T) {
	fl := &fakeFleet{}
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			var cols []RowColumn
			for _, id := range []string{"a", "b", "c", "d", "e"} {
				cols = append(cols, header(id, "s"))
			}
			return RowHooksResult{Columns: cols}, nil
		}
		return cellsFor(r.PluginID, "s", r.Rows), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(3))
	m.rc.wait()
	res, _ := m.RowHooks(remoteReq(3))
	if len(res.Columns) != 4 || res.Columns[3].PluginID != "d" || fl.nCol() != 5 {
		t.Fatalf("%+v, %d requests", res.Columns, fl.nCol())
	}
}

func TestStalledNodeNeverHoldsARead(t *testing.T) {
	fl := &fakeFleet{}
	gate := make(chan struct{})
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		<-gate
		if r.PluginID == "" {
			return RowHooksResult{Columns: []RowColumn{header("p", "s")}}, nil
		}
		return cellsFor("p", "s", r.Rows), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	for i := 0; i < 3; i++ {
		start := time.Now()
		res, err := m.RowHooks(remoteReq(500))
		if err != nil || len(res.Actions) != 500 || time.Since(start) > 200*time.Millisecond {
			t.Fatalf("read %d took %v: %d actions, %v", i, time.Since(start), len(res.Actions), err)
		}
	}
	if fl.nCol() != 1 {
		t.Fatalf("%d header requests for one stalled refresh", fl.nCol())
	}
	close(gate)
	m.rc.wait()
	res, _ := m.RowHooks(remoteReq(500))
	if len(res.Columns) != 1 || len(res.Columns[0].Cells) != 500 {
		t.Fatalf("%+v", res.Columns)
	}
}

func TestStalledNodeActionsGiveUp(t *testing.T) {
	old := relayActionsWait
	relayActionsWait = 50 * time.Millisecond
	t.Cleanup(func() { relayActionsWait = old })
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	fl := &fakeFleet{actFn: func(RowHooksRequest) (RowHooksResult, error) { <-gate; return RowHooksResult{}, nil }}
	m := Compose(nil, &fakeUI{}, nil, fl)
	start := time.Now()
	_, err := m.RowHooks(remoteReq(10))
	if !errors.Is(err, protocol.ErrUnavailable) || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestFirstNodeFailureStopsTheRefresh(t *testing.T) {
	fl := &fakeFleet{}
	var mu sync.Mutex
	running, peak := 0, 0
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			var cols []RowColumn
			for _, id := range []string{"a", "b", "c", "d"} {
				cols = append(cols, header(id, "s"))
			}
			return RowHooksResult{Columns: cols}, nil
		}
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return RowHooksResult{}, errors.New("node abc did not answer in 10s")
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(750))
	m.rc.wait()
	if n := fl.nCol(); n > 1+relayWorkers || peak > relayWorkers {
		t.Fatalf("%d requests, %d at once; 12 chunks were queued", n, peak)
	}
	res, _ := m.RowHooks(remoteReq(750))
	if len(res.Columns) != 4 {
		t.Fatalf("%+v", res.Columns)
	}
	for _, c := range res.Columns {
		if !c.Failing || len(c.Cells) != 0 {
			t.Fatalf("%+v", c)
		}
	}
}

func TestRemoteColumnsConcurrencyIsBounded(t *testing.T) {
	fl := &fakeFleet{}
	var mu sync.Mutex
	running, peak := 0, 0
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			return RowHooksResult{Columns: []RowColumn{header("a", "s"), header("b", "s"), header("c", "s")}}, nil
		}
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return cellsFor(r.PluginID, "s", r.Rows), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(500))
	m.rc.wait()
	res, _ := m.RowHooks(remoteReq(500))
	if peak < 2 || peak > relayWorkers || len(res.Columns) != 3 || len(res.Columns[2].Cells) != 500 {
		t.Fatalf("peak %d, %d columns", peak, len(res.Columns))
	}
}

func TestFailedRelayShowsOnlyOfferedColumns(t *testing.T) {
	fl := &fakeFleet{}
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			if r.Role == manifest.RoleAdmin {
				return RowHooksResult{Columns: []RowColumn{header("pub", "p"), header("adm", "a")}}, nil
			}
			return RowHooksResult{Columns: []RowColumn{header("pub", "p")}}, nil
		}
		return RowHooksResult{}, errors.New("node abc did not answer in 10s")
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	viewer := remoteReq(5)
	viewer.Role = manifest.RoleViewer
	m.RowHooks(viewer)
	m.RowHooks(remoteReq(5))
	m.rc.wait()
	res, _ := m.RowHooks(viewer)
	if len(res.Columns) != 1 || res.Columns[0].PluginID != "pub" || !res.Columns[0].Failing {
		t.Fatalf("viewer: %+v", res.Columns)
	}
	if res, _ = m.RowHooks(remoteReq(5)); len(res.Columns) != 2 {
		t.Fatalf("admin: %+v", res.Columns)
	}
}

func TestColdFillIsRecheckedAboutASecondLater(t *testing.T) {
	fl := &fakeFleet{}
	var calls atomic.Int32
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			return RowHooksResult{Columns: []RowColumn{header("p", "s")}}, nil
		}
		if calls.Add(1) == 1 {
			return RowHooksResult{Columns: []RowColumn{header("p", "s")}}, nil
		}
		return cellsFor("p", "s", r.Rows), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(20))
	time.Sleep(1600 * time.Millisecond)
	res, err := m.RowHooks(remoteReq(20))
	if err != nil || len(res.Columns) != 1 || len(res.Columns[0].Cells) != 20 {
		t.Fatalf("%+v %v", res.Columns, err)
	}
	m.rc.wait()
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d column fetches", n)
	}
}

func TestColdRecheckGivesUp(t *testing.T) {
	old := remoteRecheck
	remoteRecheck = 10 * time.Millisecond
	t.Cleanup(func() { remoteRecheck = old })
	fl := &fakeFleet{}
	var calls atomic.Int32
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID != "" {
			calls.Add(1)
		}
		return RowHooksResult{Columns: []RowColumn{header("p", "s")}}, nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(5))
	m.rc.wait()
	if n := calls.Load(); n != 1+remoteColdTries {
		t.Fatalf("%d fetches for a plugin that never has cells", n)
	}
}

func TestConcurrentReadersShareOneActionsCall(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	fl := &fakeFleet{actFn: func(r RowHooksRequest) (RowHooksResult, error) {
		calls.Add(1)
		<-gate
		return hooksFor(r), nil
	}}
	m := Compose(nil, &fakeUI{}, nil, fl)
	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := m.RowHooks(remoteReq(30))
			if err != nil || len(res.Actions) != 30 {
				bad.Add(1)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	if calls.Load() != 1 || bad.Load() != 0 {
		t.Fatalf("%d calls, %d bad readers", calls.Load(), bad.Load())
	}
}

func TestFailedActionsStillReturnCachedColumns(t *testing.T) {
	fl := &fakeFleet{}
	fl.colFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if r.PluginID == "" {
			return RowHooksResult{Columns: []RowColumn{header("p", "s")}}, nil
		}
		return cellsFor("p", "s", r.Rows), nil
	}
	var broken atomic.Bool
	fl.actFn = func(r RowHooksRequest) (RowHooksResult, error) {
		if broken.Load() {
			return RowHooksResult{}, errors.New("node abc: too many pending requests for this node")
		}
		return hooksFor(r), nil
	}
	m := Compose(nil, &fakeUI{}, nil, fl).(*composed)
	m.RowHooks(remoteReq(10))
	m.rc.wait()
	broken.Store(true)
	res, err := m.RowHooks(remoteReq(10))
	if err != nil || len(res.Actions) != 0 || len(res.Columns) != 1 || len(res.Columns[0].Cells) != 10 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := Compose(nil, &fakeUI{}, nil, fl).RowHooks(remoteReq(10)); err == nil {
		t.Fatal("no columns and no actions must still be an error")
	}
}

func TestActionsFlightKeyCoversEveryRow(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	fl := &fakeFleet{actFn: func(r RowHooksRequest) (RowHooksResult, error) {
		calls.Add(1)
		<-gate
		return hooksFor(r), nil
	}}
	m := Compose(nil, &fakeUI{}, nil, fl)
	a, b := remoteReq(30), remoteReq(30)
	a.Rows, b.Rows = slices.Clone(a.Rows), slices.Clone(b.Rows)
	b.Rows[15] = protocol.RowRef{Key: "other"}
	var wg sync.WaitGroup
	for _, r := range []RowHooksRequest{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.RowHooks(r)
		}()
	}
	for end := time.Now().Add(5 * time.Second); calls.Load() < 2 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	close(gate)
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("%d calls for two different row lists", calls.Load())
	}
}
