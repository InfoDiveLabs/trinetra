package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeRows struct {
	mu       sync.Mutex
	rowCalls []protocol.RowsRequest
	slots    []protocol.SlotRequest
	rowsFn   func(protocol.RowsRequest) (protocol.RowsResult, error)
	slotFn   func(protocol.SlotRequest) (protocol.RenderResult, error)
	actions  atomic.Int32
}

func (f *fakeRows) RenderRows(ctx context.Context, id string, req protocol.RowsRequest) (protocol.RowsResult, error) {
	f.mu.Lock()
	f.rowCalls = append(f.rowCalls, req)
	fn := f.rowsFn
	f.mu.Unlock()
	if fn == nil {
		return protocol.RowsResult{}, nil
	}
	return fn(req)
}

func (f *fakeRows) RenderSlot(ctx context.Context, id string, req protocol.SlotRequest) (protocol.RenderResult, error) {
	f.mu.Lock()
	f.slots = append(f.slots, req)
	fn := f.slotFn
	f.mu.Unlock()
	if fn == nil {
		return protocol.RenderResult{}, nil
	}
	return fn(req)
}

func (f *fakeRows) InvokeAction(ctx context.Context, id string, req protocol.ActionRequest) (protocol.ActionResult, error) {
	f.actions.Add(1)
	return protocol.ActionResult{OK: true}, nil
}

func (f *fakeRows) nRows() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rowCalls)
}

func (f *fakeRows) nSlots() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.slots)
}

func (f *fakeRows) setRows(fn func(protocol.RowsRequest) (protocol.RowsResult, error)) {
	f.mu.Lock()
	f.rowsFn = fn
	f.mu.Unlock()
}

type colRig struct {
	t    *testing.T
	inv  *fakeInv
	ui   *UI
	f    *fakeRows
	mu   sync.Mutex
	at   time.Time
	logs []string
}

func newColRig(t *testing.T) *colRig {
	t.Helper()
	r := &colRig{t: t, inv: newFakeInv(), f: &fakeRows{}, at: time.Unix(1_800_000_000, 0)}
	r.ui = NewUI(func() plugin.Inventory { return r.inv }, nil, NewRegistrar(control.NewTokens()), nil, nil)
	r.ui.caller = r.f
	r.ui.rows.now = r.clock
	r.ui.rows.logf = func(f string, a ...any) {
		r.mu.Lock()
		r.logs = append(r.logs, fmt.Sprintf(f, a...))
		r.mu.Unlock()
	}
	t.Cleanup(r.ui.rows.wait)
	return r
}

func (r *colRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.at
}

func (r *colRig) advance(d time.Duration) {
	r.mu.Lock()
	r.at = r.at.Add(d)
	r.mu.Unlock()
}

func (r *colRig) logCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.logs)
}

func colPlugin(id string, slot manifest.Slot, slotID string, perms ...manifest.Permission) plugin.Installed {
	obj := slot.Object()
	return plugin.Installed{ID: id, Version: "1.0.0", State: plugin.StateEnabled, Granted: perms,
		GrantedPlacements: []string{"column " + obj + " " + slotID},
		Manifest: manifest.Manifest{ID: id, Name: strings.ToUpper(id), Version: "1.0.0", HostAPI: "^1.5", Permissions: perms,
			Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: slot, ID: slotID, Title: "T " + slotID, Align: "end"}}}}}
}

func statPlugin(id, slotID string) plugin.Installed {
	return plugin.Installed{ID: id, Version: "1.0.0", State: plugin.StateEnabled,
		GrantedPlacements: []string{"stat dashboard " + slotID},
		Manifest: manifest.Manifest{ID: id, Name: id, Version: "1.0.0", HostAPI: "^1.5",
			Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotDashboardStat, ID: slotID, Title: "Down"}}}}}
}

func echoCells(text string) func(protocol.RowsRequest) (protocol.RowsResult, error) {
	return func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		res := protocol.RowsResult{Cells: map[string]protocol.Cell{}}
		for _, r := range req.Rows {
			res.Cells[r.Key] = protocol.Cell{Text: text + r.Key}
		}
		return res, nil
	}
}

func (r *colRig) hooks(object string, role manifest.Role, keys ...string) plugin.RowHooksResult {
	r.t.Helper()
	rows := make([]protocol.RowRef, len(keys))
	for i, k := range keys {
		rows[i] = protocol.RowRef{Key: k}
	}
	res, err := r.ui.RowHooks(plugin.RowHooksRequest{Object: object, Rows: rows, Role: role})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func cellsOf(res plugin.RowHooksResult, i int) map[string]protocol.Cell {
	if i >= len(res.Columns) {
		return nil
	}
	return res.Columns[i].Cells
}

func (r *colRig) dockerCol() {
	r.inv.add(colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead))
}

func TestColumnsNeverBlock(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	release := make(chan struct{})
	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return protocol.RowsResult{}, nil
	})
	t.Cleanup(func() { close(release) })
	start := time.Now()
	res := r.hooks("container", manifest.RoleViewer, "web", "db")
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("took %v", d)
	}
	if len(res.Columns) != 1 || len(res.Columns[0].Cells) != 0 || res.Columns[0].Title != "T c" || res.Columns[0].Align != "end" || res.Columns[0].PluginName != "P" {
		t.Fatalf("%+v", res.Columns)
	}
	start = time.Now()
	r.hooks("container", manifest.RoleViewer, "web", "db")
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("second call took %v", d)
	}
}

func TestColumnCacheLifecycle(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	r.f.setRows(echoCells("v-"))
	res := r.hooks("container", manifest.RoleViewer, "web")
	if len(cellsOf(res, 0)) != 0 {
		t.Fatalf("miss returned cells: %+v", res.Columns)
	}
	r.ui.rows.wait()
	if r.f.nRows() != 1 {
		t.Fatalf("%d refreshes", r.f.nRows())
	}
	res = r.hooks("container", manifest.RoleViewer, "web")
	if c := cellsOf(res, 0)["web"]; c.Text != "v-web" {
		t.Fatalf("%+v", res.Columns)
	}
	r.advance(14 * time.Second)
	r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	if r.f.nRows() != 1 {
		t.Fatalf("refreshed inside the fresh window: %d", r.f.nRows())
	}

	r.advance(2 * time.Second)
	gate := make(chan struct{})
	r.f.setRows(func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		<-gate
		return echoCells("w-")(req)
	})
	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := r.ui.RowHooks(plugin.RowHooksRequest{Object: "container", Rows: []protocol.RowRef{{Key: "web"}}, Role: manifest.RoleViewer})
			if err != nil || cellsOf(res, 0)["web"].Text != "v-web" {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d calls did not get the stale cell", bad.Load())
	}
	close(gate)
	r.ui.rows.wait()
	if r.f.nRows() != 2 {
		t.Fatalf("ten concurrent calls made %d refreshes, want 1 more", r.f.nRows()-1)
	}
	if c := cellsOf(r.hooks("container", manifest.RoleViewer, "web"), 0)["web"]; c.Text != "w-web" {
		t.Fatalf("%+v", c)
	}

	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		return protocol.RowsResult{}, errors.New("down")
	})
	r.advance(rowUsable + time.Second)
	res = r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	if len(cellsOf(res, 0)) != 0 {
		t.Fatalf("expired cell served: %+v", res.Columns)
	}
}

func TestColumnFailurePause(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		return protocol.RowsResult{}, errors.New("down")
	})
	for i := 0; i < rowFailLimit; i++ {
		r.hooks("container", manifest.RoleViewer, "web")
		r.ui.rows.wait()
	}
	if n := r.f.nRows(); n != rowFailLimit {
		t.Fatalf("%d calls", n)
	}
	res := r.hooks("container", manifest.RoleViewer, "web")
	if !res.Columns[0].Failing {
		t.Fatal("not failing")
	}
	r.advance(59 * time.Second)
	r.hooks("container", manifest.RoleViewer, "web")
	r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	if n := r.f.nRows(); n != rowFailLimit {
		t.Fatalf("called during the pause: %d", n)
	}
	if r.logCount() != 1 {
		t.Fatalf("logs %v", r.logs)
	}
	r.advance(2 * time.Second)
	r.f.setRows(echoCells("ok-"))
	r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	if r.f.nRows() != rowFailLimit+1 {
		t.Fatalf("no refresh after the pause: %d", r.f.nRows())
	}
	res = r.hooks("container", manifest.RoleViewer, "web")
	if res.Columns[0].Failing || res.Columns[0].Cells["web"].Text != "ok-web" {
		t.Fatalf("%+v", res.Columns)
	}
}

func TestColumnInvalidResults(t *testing.T) {
	m := 0.5
	many := protocol.RowsResult{Cells: map[string]protocol.Cell{}}
	for i := 0; i <= protocol.MaxHookRows; i++ {
		many.Cells[fmt.Sprintf("k%d", i)] = protocol.Cell{Text: "x"}
	}
	for name, res := range map[string]protocol.RowsResult{
		"unrequested": {Cells: map[string]protocol.Cell{"ghost": {Text: "x"}}},
		"meter":       {Cells: map[string]protocol.Cell{"web": {Meter: &m}}},
		"many":        many,
	} {
		r := newColRig(t)
		r.dockerCol()
		r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) { return res, nil })
		r.hooks("container", manifest.RoleViewer, "web")
		r.ui.rows.wait()
		got := r.hooks("container", manifest.RoleViewer, "web")
		r.ui.rows.wait()
		if len(cellsOf(got, 0)) != 0 {
			t.Errorf("%s: stored %+v", name, got.Columns)
		}
		e := r.ui.rows.m[rowKey{plugin: "p", slotID: "c", slot: manifest.SlotContainerColumn, role: manifest.RoleViewer}]
		if e == nil || e.fails < 1 {
			t.Errorf("%s: not counted as a failure", name)
		}
	}

	r := newColRig(t)
	r.dockerCol()
	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		return protocol.RowsResult{Cells: map[string]protocol.Cell{"web": {Text: "ev‮il"}, "db": {Text: "fine"}, "c1": {Text: "a\u0085b"}, "c0": {Text: "a\x01b"}}}, nil
	})
	r.hooks("container", manifest.RoleViewer, "web", "db", "c1", "c0")
	r.ui.rows.wait()
	got := cellsOf(r.hooks("container", manifest.RoleViewer, "web", "db", "c1", "c0"), 0)
	if !got["web"].Empty || !got["c1"].Empty || !got["c0"].Empty || got["web"].Text != "" || got["db"].Text != "fine" {
		t.Fatalf("%+v", got)
	}
}

func TestColumnHrefChecked(t *testing.T) {
	r := newColRig(t)
	p := colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead)
	p.Manifest.Contributes.Slots = append(p.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotNavPage, ID: "main", Title: "Main"})
	r.inv.add(p)
	hrefs := map[string]string{"ok": "trinetra:core/alerts", "page": "trinetra:page/main", "nopage": "trinetra:page/other", "js": "javascript:alert(1)",
		"https": "https://example.com/x", "plain": "http://example.com/x", "bigs": "https://example.com/" + strings.Repeat("a", maxCellHref), "unlisted": "trinetra:core/nope", "big": "trinetra:core/container?name=" + strings.Repeat("a", protocol.MaxLinkURL), "settings": "trinetra:settings"}
	r.f.setRows(func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		res := protocol.RowsResult{Cells: map[string]protocol.Cell{}}
		for k, h := range hrefs {
			res.Cells[k] = protocol.Cell{Text: "x", Href: h}
		}
		return res, nil
	})
	keys := []string{"ok", "page", "nopage", "js", "https", "plain", "bigs", "unlisted", "big", "settings"}
	r.hooks("container", manifest.RoleViewer, keys...)
	r.ui.rows.wait()
	got := cellsOf(r.hooks("container", manifest.RoleViewer, keys...), 0)
	for _, k := range []string{"ok", "page", "settings", "https"} {
		if got[k].Href != hrefs[k] {
			t.Errorf("%s: %+v", k, got[k])
		}
	}
	for _, k := range []string{"nopage", "js", "plain", "bigs", "unlisted", "big"} {
		if !got[k].Empty || got[k].Href != "" {
			t.Errorf("%s: %+v", k, got[k])
		}
	}
}

func TestColumnGates(t *testing.T) {
	cases := []struct {
		slot manifest.Slot
		perm manifest.Permission
		obj  string
	}{
		{manifest.SlotContainerColumn, manifest.PermDockerRead, "container"},
		{manifest.SlotServiceColumn, manifest.PermSystemdRead, "service"},
		{manifest.SlotProcessColumn, manifest.PermProcRead, "process"},
		{manifest.SlotNodeColumn, manifest.PermFleetRead, "node"},
		{manifest.SlotAlertColumn, manifest.PermAlertsRead, "alert"},
		{manifest.SlotErrorColumn, manifest.PermErrorsRead, "error"},
	}
	for _, c := range cases {
		t.Run(c.obj, func(t *testing.T) {
			r := newColRig(t)
			r.f.setRows(echoCells("v-"))
			r.inv.add(colPlugin("none", c.slot, "s"))
			r.inv.add(colPlugin("wrong", c.slot, "s", manifest.PermMetricsRead))
			r.inv.add(colPlugin("good", c.slot, "s", c.perm))
			res := r.hooks(c.obj, manifest.RoleViewer, "k1")
			r.ui.rows.wait()
			if len(res.Columns) != 1 || res.Columns[0].PluginID != "good" || r.f.nRows() != 1 {
				t.Fatalf("columns %+v, %d calls", res.Columns, r.f.nRows())
			}
			req := r.f.rowCalls[0]
			if req.Role != manifest.RoleViewer || req.Slot != c.slot || req.SlotID != "s" || len(req.Rows) != 1 {
				t.Fatalf("%+v", req)
			}
		})
	}

	r := newColRig(t)
	r.f.setRows(echoCells("v-"))
	p := colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead)
	p.GrantedPlacements = nil
	r.inv.add(p)
	if res := r.hooks("container", manifest.RoleViewer, "web"); len(res.Columns) != 0 || r.f.nRows() != 0 {
		t.Fatalf("placement not granted: %+v", res.Columns)
	}
	p = colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead)
	p.Manifest.Contributes.Slots[0].MinRole = manifest.RoleAdmin
	r.inv.add(p)
	if res := r.hooks("container", manifest.RoleViewer, "web"); len(res.Columns) != 0 || r.f.nRows() != 0 {
		t.Fatalf("min_role: %+v", res.Columns)
	}
	r.hooks("container", manifest.RoleAdmin, "web")
	r.ui.rows.wait()
	if c := cellsOf(r.hooks("container", manifest.RoleAdmin, "web"), 0)["web"]; c.Text != "v-web" {
		t.Fatalf("admin: %+v", c)
	}
	if res := r.hooks("container", manifest.RoleViewer, "web"); len(res.Columns) != 0 {
		t.Fatalf("viewer got admin cells: %+v", res.Columns)
	}
	p.Manifest.Contributes.Slots[0].MinRole = manifest.RoleViewer
	r.inv.add(p)
	if c := cellsOf(r.hooks("container", manifest.RoleViewer, "web"), 0)["web"]; c.Text != "" {
		t.Fatalf("viewer served admin's cache: %+v", c)
	}
	r.ui.rows.wait()
	for _, req := range r.f.rowCalls {
		if req.Role == "" {
			t.Fatal("request without role")
		}
	}
	p.State = plugin.StateInstalled
	r.inv.add(p)
	if res := r.hooks("container", manifest.RoleAdmin, "web"); len(res.Columns) != 0 {
		t.Fatal("disabled plugin has a column")
	}
}

func TestColumnCaps(t *testing.T) {
	r := newColRig(t)
	r.f.setRows(echoCells("v-"))
	rows := make([]protocol.RowRef, protocol.MaxHookRows)
	for i := range rows {
		rows[i] = protocol.RowRef{Key: fmt.Sprintf("r%03d", i)}
	}
	r.dockerCol()
	if _, err := r.ui.RowHooks(plugin.RowHooksRequest{Object: "container", Rows: rows, Role: manifest.RoleViewer}); err != nil {
		t.Fatal(err)
	}
	r.ui.rows.wait()
	req := r.f.rowCalls[0]
	if len(req.Rows) != 500 || req.Rows[0].Key != "r000" || req.Rows[499].Key != "r499" {
		t.Fatalf("%d rows", len(req.Rows))
	}
	over := append(rows, protocol.RowRef{Key: "extra"})
	if _, err := r.ui.RowHooks(plugin.RowHooksRequest{Object: "container", Rows: over, Role: manifest.RoleViewer}); err == nil {
		t.Fatal("501 rows accepted; the caller chunks")
	}

	r = newColRig(t)
	r.f.setRows(echoCells("v-"))
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		p := colPlugin(id, manifest.SlotNodeColumn, "col", manifest.PermFleetRead)
		p.Manifest.Contributes.Slots[0].Order = 10 + i
		r.inv.add(p)
	}
	res := r.hooks("node", manifest.RoleViewer, "n1")
	if len(res.Columns) != 4 || res.Columns[0].PluginID != "a" || res.Columns[3].PluginID != "d" {
		t.Fatalf("%+v", res.Columns)
	}
	r.hooks("node", manifest.RoleViewer, "n1")
	r.ui.rows.wait()
	if r.logCount() != 1 || !strings.Contains(r.logs[0], "col") || !strings.Contains(r.logs[0], "e") {
		t.Fatalf("logs %v", r.logs)
	}
	if r.f.nRows() != 4 {
		t.Fatalf("%d refreshes for 4 columns", r.f.nRows())
	}

	r = newColRig(t)
	r.dockerCol()
	r.f.setRows(echoCells("v-"))
	for i := 0; i < rowMaxKeys+1; i++ {
		r.hooks("container", manifest.RoleViewer, "k")
		r.ui.rows.wait()
		r.ui.rows.mu.Lock()
		r.ui.rows.entry(rowKey{plugin: "p", slotID: "c", slot: manifest.SlotContainerColumn, node: fmt.Sprintf("n%d", i), role: manifest.RoleViewer})
		r.ui.rows.mu.Unlock()
	}
	if n := len(r.ui.rows.m); n != rowMaxKeys {
		t.Fatalf("%d keys", n)
	}
	if _, ok := r.ui.rows.m[rowKey{plugin: "p", slotID: "c", slot: manifest.SlotContainerColumn, node: "n0", role: manifest.RoleViewer}]; ok {
		t.Fatal("the least recently used key survived")
	}
}

func TestCacheInvalidation(t *testing.T) {
	for name, inval := range map[string]func(r *colRig){
		"restart":  func(r *colRig) { r.ui.InvalidateRows("p") },
		"settings": func(r *colRig) { r.ui.InvalidateRows("p") },
		"action": func(r *colRig) {
			r.inv.add(withAction(colPlugin("p", manifest.SlotContainerColumn, "c", manifest.PermDockerRead)))
			if _, err := r.ui.InvokeAction(protocol.UIActionRequest{PluginID: "p", Request: protocol.ActionRequest{Action: "go", User: protocol.UserContext{Role: manifest.RoleViewer}}}); err != nil {
				r.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newColRig(t)
			r.dockerCol()
			r.inv.add(colPlugin("q", manifest.SlotContainerColumn, "c", manifest.PermDockerRead))
			r.f.setRows(echoCells("v-"))
			r.hooks("container", manifest.RoleViewer, "web")
			r.ui.rows.wait()
			if len(cellsOf(r.hooks("container", manifest.RoleViewer, "web"), 0)) != 1 {
				t.Fatal("not cached")
			}
			inval(r)
			res := r.hooks("container", manifest.RoleViewer, "web")
			for _, c := range res.Columns {
				if c.PluginID == "p" && len(c.Cells) != 0 {
					t.Fatalf("p kept cells: %+v", c)
				}
				if c.PluginID == "q" && len(c.Cells) != 1 {
					t.Fatalf("q lost cells: %+v", c)
				}
			}
		})
	}
}

func withAction(p plugin.Installed) plugin.Installed {
	p.Manifest.Contributes.Actions = []manifest.ActionDecl{{ID: "go", Label: "Go", MinRole: manifest.RoleViewer}}
	return p
}

func TestInvalidationDiscardsRunningRefresh(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	gate := make(chan struct{})
	r.f.setRows(func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		<-gate
		return echoCells("old-")(req)
	})
	r.hooks("container", manifest.RoleViewer, "web")
	r.ui.InvalidateRows("p")
	close(gate)
	r.ui.rows.wait()
	if len(cellsOf(r.hooks("container", manifest.RoleViewer, "web"), 0)) != 0 {
		t.Fatal("a refresh that began before the invalidation was stored")
	}
}

func TestServiceInvalidatesRows(t *testing.T) {
	for name, call := range map[string]func(s *Service){
		"register":   func(s *Service) { _, _ = s.Register("p", nil, false) },
		"unregister": func(s *Service) { s.Unregister("p") },
		"config":     func(s *Service) { s.NotifyConfig("p", protocol.ConfigResponse{}) },
		"forget":     func(s *Service) { s.Forget("p") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newColRig(t)
			r.dockerCol()
			r.f.setRows(echoCells("v-"))
			s, err := NewService(ServiceDeps{StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return r.inv }, Core: &fakeCore{}})
			if err != nil {
				t.Fatal(err)
			}
			s.UI.caller, s.UI.rows.now = r.f, r.clock
			rows := []protocol.RowRef{{Key: "web"}}
			q := plugin.RowHooksRequest{Object: "container", Rows: rows, Role: manifest.RoleViewer}
			_, _ = s.UI.RowHooks(q)
			s.UI.rows.wait()
			if res, _ := s.UI.RowHooks(q); len(cellsOf(res, 0)) != 1 {
				t.Fatal("not cached")
			}
			call(s)
			s.UI.rows.wait()
			if res, _ := s.UI.RowHooks(q); len(cellsOf(res, 0)) != 0 {
				t.Fatal("cells survived")
			}
			s.UI.rows.wait()
		})
	}
}

func TestProcessCellsNotSharedAcrossPIDReuse(t *testing.T) {
	r := newColRig(t)
	r.inv.add(colPlugin("p", manifest.SlotProcessColumn, "c", manifest.PermProcRead))
	r.f.setRows(echoCells("v-"))
	r.hooks("process", manifest.RoleViewer, "1234:100")
	r.ui.rows.wait()
	res := r.hooks("process", manifest.RoleViewer, "1234:100", "1234:200")
	if c := cellsOf(res, 0); c["1234:100"].Text != "v-1234:100" || len(c) != 1 {
		t.Fatalf("%+v", c)
	}
	r.ui.rows.wait()
	if r.f.nRows() != 2 {
		t.Fatal("new key should trigger a refresh")
	}
}

func TestStatTiles(t *testing.T) {
	stat := func(w ...protocol.Widget) func(protocol.SlotRequest) (protocol.RenderResult, error) {
		return func(protocol.SlotRequest) (protocol.RenderResult, error) {
			return protocol.RenderResult{Widgets: w}, nil
		}
	}
	one := protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "3", Tone: "warn", Href: "trinetra:core/alerts"}}
	tiles := func(r *colRig, role manifest.Role) []plugin.StatTile {
		t.Helper()
		out, err := r.ui.StatTiles(role)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	r := newColRig(t)
	r.inv.add(statPlugin("u", "down"))
	r.f.slotFn = stat(one)
	if got := tiles(r, manifest.RoleViewer); len(got) != 0 {
		t.Fatalf("uncached tile: %+v", got)
	}
	r.ui.rows.wait()
	got := tiles(r, manifest.RoleViewer)
	if len(got) != 1 || got[0].Stat.Value != "3" || got[0].Title != "Down" || got[0].PluginID != "u" || got[0].SlotID != "down" {
		t.Fatalf("%+v", got)
	}
	if req := r.f.slots[0]; req.Slot != manifest.SlotDashboardStat || req.User.Name != "" || req.User.Role != manifest.RoleViewer {
		t.Fatalf("%+v", req)
	}
	tiles(r, manifest.RoleViewer)
	r.ui.rows.wait()
	if r.f.nSlots() != 1 {
		t.Fatalf("%d renders", r.f.nSlots())
	}
	r.advance(rowFresh + time.Second)
	if len(tiles(r, manifest.RoleViewer)) != 1 {
		t.Fatal("stale tile dropped")
	}
	r.ui.rows.wait()
	if r.f.nSlots() != 2 {
		t.Fatalf("%d renders", r.f.nSlots())
	}

	bad := map[string]func(protocol.SlotRequest) (protocol.RenderResult, error){
		"two":      stat(one, one),
		"nonstat":  stat(protocol.Widget{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "x"}}),
		"long":     stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1234567890123"}}),
		"empty":    stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{}}),
		"tone":     stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Tone: "pink"}}),
		"bidi":     stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1‮"}}),
		"js":       stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Href: "javascript:x"}}),
		"http":     stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Href: "http://example.com"}}),
		"unlisted": stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Href: "trinetra:core/x"}}),
	}
	for name, fn := range bad {
		r := newColRig(t)
		r.inv.add(statPlugin("u", "down"))
		r.f.slotFn = fn
		tiles(r, manifest.RoleViewer)
		r.ui.rows.wait()
		if got := tiles(r, manifest.RoleViewer); len(got) != 0 {
			t.Errorf("%s: tile %+v", name, got)
		}
		r.ui.rows.wait()
		if e := r.ui.rows.m[rowKey{plugin: "u", slotID: "down", slot: manifest.SlotDashboardStat, role: manifest.RoleViewer}]; e == nil || e.fails < 1 {
			t.Errorf("%s: not a failure", name)
		}
	}

	r = newColRig(t)
	r.inv.add(statPlugin("u", "down"))
	r.f.slotFn = stat(protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Href: "https://example.com/down"}})
	tiles(r, manifest.RoleViewer)
	r.ui.rows.wait()
	if got := tiles(r, manifest.RoleViewer); len(got) != 1 || got[0].Stat.Href != "https://example.com/down" {
		t.Fatalf("https stat link: %+v", got)
	}

	r = newColRig(t)
	r.inv.add(statPlugin("u", "down"))
	r.f.slotFn = stat()
	tiles(r, manifest.RoleViewer)
	r.ui.rows.wait()
	if got := tiles(r, manifest.RoleViewer); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	r.ui.rows.wait()
	if e := r.ui.rows.m[rowKey{plugin: "u", slotID: "down", slot: manifest.SlotDashboardStat, role: manifest.RoleViewer}]; e.fails != 0 || !e.statSet {
		t.Fatalf("zero widgets: %+v", e)
	}

	r = newColRig(t)
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		p := statPlugin(id, "s")
		p.Manifest.Contributes.Slots[0].Order = 10 + i
		r.inv.add(p)
	}
	r.f.slotFn = stat(one)
	tiles(r, manifest.RoleViewer)
	r.ui.rows.wait()
	got = tiles(r, manifest.RoleViewer)
	if len(got) != 5 || got[0].PluginID != "a" || got[4].PluginID != "e" {
		t.Fatalf("every granted tile is returned, the web applies the user's choice and the cap: %+v", got)
	}
}

func TestStatNeverBlocks(t *testing.T) {
	r := newColRig(t)
	r.inv.add(statPlugin("u", "down"))
	release := make(chan struct{})
	r.f.slotFn = func(protocol.SlotRequest) (protocol.RenderResult, error) {
		<-release
		return protocol.RenderResult{}, nil
	}
	t.Cleanup(func() { close(release) })
	start := time.Now()
	got, err := r.ui.StatTiles(manifest.RoleViewer)
	if err != nil || len(got) != 0 || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("%v %v %v", got, err, time.Since(start))
	}
}

func TestStatTilesGates(t *testing.T) {
	r := newColRig(t)
	p := statPlugin("u", "down")
	p.GrantedPlacements = nil
	r.inv.add(p)
	q := statPlugin("v", "down")
	q.Manifest.Contributes.Slots[0].MinRole = manifest.RoleAdmin
	r.inv.add(q)
	r.f.slotFn = func(protocol.SlotRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1"}}}}, nil
	}
	_, _ = r.ui.StatTiles(manifest.RoleViewer)
	r.ui.rows.wait()
	if got, _ := r.ui.StatTiles(manifest.RoleViewer); len(got) != 0 || r.f.nSlots() != 0 {
		t.Fatalf("%+v %d", got, r.f.nSlots())
	}
	_, _ = r.ui.StatTiles(manifest.RoleAdmin)
	r.ui.rows.wait()
	if got, _ := r.ui.StatTiles(manifest.RoleAdmin); len(got) != 1 || got[0].PluginID != "v" {
		t.Fatalf("%+v", got)
	}
}

func TestColumnNodeSpellingsShareOneEntry(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	r.f.setRows(echoCells("v-"))
	for _, node := range []string{"", "self", ""} {
		_, err := r.ui.RowHooks(plugin.RowHooksRequest{Node: node, Object: "container", Rows: []protocol.RowRef{{Key: "web"}}, Role: manifest.RoleViewer})
		if err != nil {
			t.Fatal(err)
		}
		r.ui.rows.wait()
	}
	if r.f.nRows() != 1 || len(r.ui.rows.m) != 1 {
		t.Fatalf("%d refreshes, %d entries", r.f.nRows(), len(r.ui.rows.m))
	}
}

func TestBusyPluginIsNotFailing(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		return protocol.RowsResult{}, protocol.ErrBusy
	})
	for i := 0; i < rowFailLimit+2; i++ {
		r.hooks("container", manifest.RoleViewer, "web")
		r.ui.rows.wait()
	}
	if got := r.hooks("container", manifest.RoleViewer, "web"); got.Columns[0].Failing || r.logCount() != 0 {
		t.Fatalf("busy counted as failure: %+v %v", got.Columns, r.logs)
	}
	r.ui.rows.wait()
	if n := r.f.nRows(); n != rowFailLimit+3 {
		t.Fatalf("%d calls: a busy plugin must keep being tried", n)
	}
	r.f.setRows(echoCells("v-"))
	r.hooks("container", manifest.RoleViewer, "web")
	r.ui.rows.wait()
	if c := cellsOf(r.hooks("container", manifest.RoleViewer, "web"), 0)["web"]; c.Text != "v-web" {
		t.Fatalf("%+v", c)
	}
}

func TestRowHooksParts(t *testing.T) {
	r := rowRig(t)
	p, _ := r.inv.Get("ctl")
	p.Granted = []manifest.Permission{manifest.PermDockerRead}
	p.GrantedPlacements = append(p.GrantedPlacements, "column container c")
	p.Manifest.Contributes.Slots = append(p.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotContainerColumn, ID: "c", Title: "C"})
	r.inv.add(p)
	f := &fakeRows{}
	f.setRows(echoCells("v-"))
	r.s.UI.caller = f
	rows := []protocol.RowRef{{Key: "web", State: "running"}}
	q := plugin.RowHooksRequest{Object: "container", Rows: rows, Role: manifest.RoleAdmin}

	q.Part = plugin.PartActions
	res, err := r.s.UI.RowHooks(q)
	if err != nil || len(res.Columns) != 0 || len(res.Actions["web"]) == 0 || f.nRows() != 0 {
		t.Fatalf("actions part: %+v %v", res, err)
	}
	q.Part = plugin.PartColumns
	q.PluginID = "other"
	if res, _ = r.s.UI.RowHooks(q); len(res.Columns) != 0 {
		t.Fatalf("another plugin's columns: %+v", res)
	}
	q.PluginID = "ctl"
	res, _ = r.s.UI.RowHooks(q)
	r.s.UI.rows.wait()
	if len(res.Columns) != 1 || len(res.Actions) != 0 {
		t.Fatalf("columns part: %+v", res)
	}
}

func TestColumnChunksShareOneEntry(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	gate := make(chan struct{})
	r.f.setRows(func(req protocol.RowsRequest) (protocol.RowsResult, error) {
		<-gate
		return echoCells("v-")(req)
	})
	keys := func(from, to int) []string {
		var k []string
		for i := from; i < to; i++ {
			k = append(k, fmt.Sprintf("r%03d", i))
		}
		return k
	}
	r.hooks("container", manifest.RoleViewer, keys(0, 500)...)
	r.hooks("container", manifest.RoleViewer, keys(500, 800)...)
	close(gate)
	r.ui.rows.wait()
	if n := r.f.nRows(); n != 1 {
		t.Fatalf("%d refreshes while one was in flight", n)
	}
	r.hooks("container", manifest.RoleViewer, keys(500, 800)...)
	r.ui.rows.wait()
	if got := r.hooks("container", manifest.RoleViewer, keys(500, 800)...); len(cellsOf(got, 0)) != 300 {
		t.Fatalf("%d cells", len(cellsOf(got, 0)))
	}
	if got := r.hooks("container", manifest.RoleViewer, keys(0, 500)...); len(cellsOf(got, 0)) != 500 {
		t.Fatalf("%d cells", len(cellsOf(got, 0)))
	}
	for _, c := range r.f.rowCalls {
		if len(c.Rows) > protocol.MaxHookRows {
			t.Fatalf("%d rows sent", len(c.Rows))
		}
	}
}

func TestColumnHeadersWithoutRows(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	adm := colPlugin("adm", manifest.SlotContainerColumn, "a", manifest.PermDockerRead)
	adm.Manifest.Contributes.Slots[0].MinRole = manifest.RoleAdmin
	r.inv.add(adm)
	r.inv.add(colPlugin("noperm", manifest.SlotContainerColumn, "n"))
	get := func(role manifest.Role) []plugin.RowColumn {
		res, err := r.ui.RowHooks(plugin.RowHooksRequest{Object: "container", Role: role, Part: plugin.PartColumns})
		if err != nil {
			t.Fatal(err)
		}
		return res.Columns
	}
	if got := get(manifest.RoleViewer); len(got) != 1 || got[0].PluginID != "p" || got[0].Title != "T c" {
		t.Fatalf("viewer: %+v", got)
	}
	if got := get(manifest.RoleAdmin); len(got) != 2 {
		t.Fatalf("admin: %+v", got)
	}
	r.ui.rows.wait()
	if r.f.nRows() != 0 {
		t.Fatal("a header request called the plugin")
	}
}

func TestOneOversizedCellKeepsTheColumn(t *testing.T) {
	r := newColRig(t)
	r.dockerCol()
	long := strings.Repeat("é", protocol.MaxRowCellText)
	r.f.setRows(func(protocol.RowsRequest) (protocol.RowsResult, error) {
		return protocol.RowsResult{Cells: map[string]protocol.Cell{"web": {Text: long}, "db": {Text: "fine"}}}, nil
	})
	r.hooks("container", manifest.RoleViewer, "web", "db")
	r.ui.rows.wait()
	res := r.hooks("container", manifest.RoleViewer, "web", "db")
	if res.Columns[0].Failing {
		t.Fatalf("column failing: %+v", res.Columns)
	}
	cells := cellsOf(res, 0)
	if cells["db"].Text != "fine" {
		t.Fatalf("the other row lost its value: %+v", cells)
	}
	got := cells["web"].Text
	if len(got) > protocol.MaxRowCellText || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) || !strings.HasPrefix(got, "éé") {
		t.Fatalf("web cell = %q (%d bytes)", got, len(got))
	}
}
