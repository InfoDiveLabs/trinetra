package plugin

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
	"maps"
	"slices"
	"sync"
	"time"
)

type composed struct {
	Lifecycle
	CatalogSource
	ui    UI
	fleet FleetOps
	rc    remoteCols
	afMu  sync.Mutex
	af    map[actionsKey]*actionsFlight
}

// Compose builds a Manager from parts; a nil part answers ErrUnavailable. UI calls whose Node is not "" or "self" go to f.Relay*.
func Compose(l Lifecycle, u UI, c CatalogSource, f FleetOps) Manager {
	m := &composed{ui: u, fleet: f}
	if l != nil {
		m.Lifecycle = l
	} else {
		m.Lifecycle = noLifecycle{}
	}
	if c != nil {
		m.CatalogSource = c
	} else {
		m.CatalogSource = noCatalog{}
	}
	return m
}

// IsLocalNode reports whether node is "" or "self".
func IsLocalNode(node string) bool { return node == "" || node == "self" }

func (m *composed) Slots(node string, slot manifest.Slot) ([]SlotOffer, error) {
	if IsLocalNode(node) {
		if m.ui == nil {
			return nil, protocol.ErrUnavailable
		}
		return m.ui.Slots(slot)
	}
	if m.fleet == nil {
		return nil, protocol.ErrUnavailable
	}
	return m.fleet.RelaySlots(node, slot)
}

func (m *composed) RenderSlot(r UIRequest) (protocol.RenderResult, error) {
	if IsLocalNode(r.Node) {
		if m.ui == nil {
			return protocol.RenderResult{}, protocol.ErrUnavailable
		}
		return m.ui.RenderSlot(r)
	}
	if m.fleet == nil {
		return protocol.RenderResult{}, protocol.ErrUnavailable
	}
	return m.fleet.RelayRender(r)
}

func (m *composed) InvokeAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	if IsLocalNode(r.Node) {
		if m.ui == nil {
			return protocol.ActionResult{}, protocol.ErrUnavailable
		}
		return m.ui.InvokeAction(r)
	}
	if m.fleet == nil {
		return protocol.ActionResult{}, protocol.ErrUnavailable
	}
	return m.fleet.RelayAction(r)
}

func (m *composed) ActionRefusal(r ActionRefusalRequest) (ActionRefusalResult, error) {
	if IsLocalNode(r.Node) {
		if m.ui == nil {
			return ActionRefusalResult{}, protocol.ErrUnavailable
		}
		return m.ui.ActionRefusal(r)
	}
	if m.fleet == nil {
		return ActionRefusalResult{}, protocol.ErrUnavailable
	}
	return m.fleet.RelayRefusal(r)
}

// RowHooks answers for any number of rows by asking for at most protocol.MaxHookRows at a time; services and processes get columns but no actions, and errors always use this node's plugins. For another node, actions and each plugin's columns travel in separate calls, so one plugin's oversized or failing columns cannot take away the rest.
func (m *composed) RowHooks(r RowHooksRequest) (RowHooksResult, error) {
	if r.Object == "error" {
		r.Node = ""
	}
	var out RowHooksResult
	step := protocol.MaxHookRows
	remote := !IsLocalNode(r.Node)
	if remote {
		r.Part = PartActions
	}
	noActions := remote && (r.Object == "service" || r.Object == "process")
	var actErr error
	if !noActions {
		out, actErr = m.hookBatches(r, step, remote)
		if actErr != nil {
			out = RowHooksResult{}
		}
	}
	if remote {
		r.Part = PartColumns
		out.Columns = m.remoteColumns(r)
		if actErr != nil && len(out.Columns) > 0 {
			return out, nil
		}
	}
	if actErr != nil {
		return RowHooksResult{}, actErr
	}
	return out, nil
}

// hookBatches asks for r in batches of step rows; for another node it gives up after relayActionsWait so that a stalled child cannot hold the caller.
func (m *composed) hookBatches(r RowHooksRequest, step int, remote bool) (RowHooksResult, error) {
	run := func() (RowHooksResult, error) {
		var out RowHooksResult
		rows := r.Rows
		for first := true; first || len(rows) > 0; first = false {
			n := min(len(rows), step)
			part := r
			part.Rows, rows = rows[:n], rows[n:]
			res, err := m.rowHooksBatch(part)
			if err != nil {
				return RowHooksResult{}, err
			}
			for _, col := range res.Columns {
				mergeColumn(&out.Columns, col)
			}
			for k, a := range res.Actions {
				if out.Actions == nil {
					out.Actions = map[string][]RowAction{}
				}
				out.Actions[k] = a
			}
		}
		return out, nil
	}
	if !remote {
		return run()
	}
	f := m.actionsFlight(r, run)
	t := time.NewTimer(relayActionsWait)
	defer t.Stop()
	select {
	case <-f.done:
		return f.res.clone(), f.err
	case <-t.C:
		return RowHooksResult{}, fmt.Errorf("%w: node %s did not answer in time", protocol.ErrUnavailable, r.Node)
	}
}

type actionsKey struct {
	node, object string
	role         manifest.Role
	n            int
	rows         [sha256.Size]byte
}

type actionsFlight struct {
	done chan struct{}
	res  RowHooksResult
	err  error
}

func (r RowHooksResult) clone() RowHooksResult {
	if r.Actions != nil {
		r.Actions = maps.Clone(r.Actions)
	}
	r.Columns = slices.Clone(r.Columns)
	return r
}

// actionsFlight returns the relay call in progress for the same node, table, role and rows, or starts run as that call.
func (m *composed) actionsFlight(r RowHooksRequest, run func() (RowHooksResult, error)) *actionsFlight {
	h := sha256.New()
	for _, row := range r.Rows {
		fmt.Fprintf(h, "%d:%s,", len(row.Key), row.Key)
	}
	k := actionsKey{node: r.Node, object: r.Object, role: r.Role, n: len(r.Rows)}
	h.Sum(k.rows[:0])
	m.afMu.Lock()
	defer m.afMu.Unlock()
	if f := m.af[k]; f != nil {
		return f
	}
	if m.af == nil {
		m.af = map[actionsKey]*actionsFlight{}
	}
	f := &actionsFlight{done: make(chan struct{})}
	m.af[k] = f
	safego.Once("plugins:relay", func(context.Context) {
		defer func() {
			m.afMu.Lock()
			delete(m.af, k)
			m.afMu.Unlock()
			close(f.done)
		}()
		f.res, f.err = run()
	})
	return f
}

func mergeColumn(cols *[]RowColumn, col RowColumn) {
	i := slices.IndexFunc(*cols, func(o RowColumn) bool { return o.PluginID == col.PluginID && o.SlotID == col.SlotID })
	if i < 0 {
		*cols = append(*cols, col)
		return
	}
	o := &(*cols)[i]
	o.Failing = o.Failing || col.Failing
	if o.Cells == nil {
		o.Cells = map[string]protocol.Cell{}
	}
	maps.Copy(o.Cells, col.Cells)
}

// OfferLess orders slot offers by order, then plugin id, then slot id.
func OfferLess(a, b SlotOffer) bool {
	if oa, ob := (manifest.SlotDecl{Order: a.Order}).SortOrder(), (manifest.SlotDecl{Order: b.Order}).SortOrder(); oa != ob {
		return oa < ob
	}
	if a.PluginID != b.PluginID {
		return a.PluginID < b.PluginID
	}
	return a.SlotID < b.SlotID
}

func (m *composed) rowHooksBatch(r RowHooksRequest) (RowHooksResult, error) {
	if IsLocalNode(r.Node) {
		if m.ui == nil {
			return RowHooksResult{}, protocol.ErrUnavailable
		}
		return m.ui.RowHooks(r)
	}
	if m.fleet == nil {
		return RowHooksResult{}, protocol.ErrUnavailable
	}
	return m.fleet.RelayRowHooks(r)
}

func (m *composed) StatTiles(node string, role manifest.Role) ([]StatTile, error) {
	if IsLocalNode(node) {
		if m.ui == nil {
			return nil, protocol.ErrUnavailable
		}
		return m.ui.StatTiles(role)
	}
	if m.fleet == nil {
		return nil, protocol.ErrUnavailable
	}
	return m.fleet.RelayStatTiles(StatTilesRequest{Node: node, Role: role})
}

func (m *composed) Push(r PushRequest) (PushResult, error) {
	if m.fleet == nil {
		return PushResult{}, protocol.ErrUnavailable
	}
	return m.fleet.Push(r)
}

func (m *composed) NodeStates(id string) ([]NodeState, error) {
	if m.fleet == nil {
		return nil, protocol.ErrUnavailable
	}
	return m.fleet.NodeStates(id)
}

type noCatalog struct{}

func (noCatalog) Catalog(bool) (Catalog, error) { return Catalog{}, protocol.ErrUnavailable }

type noLifecycle struct{}

func (noLifecycle) List() ([]Status, error)    { return nil, protocol.ErrUnavailable }
func (noLifecycle) Get(string) (Status, error) { return Status{}, protocol.ErrUnavailable }
func (noLifecycle) Install(InstallRequest) (InstallResult, error) {
	return InstallResult{}, protocol.ErrUnavailable
}
func (noLifecycle) Enable(EnableRequest) error                   { return protocol.ErrUnavailable }
func (noLifecycle) SetTargets(SetTargetsRequest) error           { return protocol.ErrUnavailable }
func (noLifecycle) Disable(string, string, string) error         { return protocol.ErrUnavailable }
func (noLifecycle) Remove(string, string, string) error          { return protocol.ErrUnavailable }
func (noLifecycle) Update(UpdateRequest) ([]UpdateResult, error) { return nil, protocol.ErrUnavailable }
func (noLifecycle) SetConfig(SetConfigRequest) error             { return protocol.ErrUnavailable }
func (noLifecycle) Config(string) (RedactedConfig, error) {
	return RedactedConfig{}, protocol.ErrUnavailable
}
func (noLifecycle) File(string, string) (manifest.FileDecl, []byte, error) {
	return manifest.FileDecl{}, nil, protocol.ErrUnavailable
}
func (noLifecycle) PackageFile(string) (PackageInfo, error) {
	return PackageInfo{}, protocol.ErrUnavailable
}
func (noLifecycle) DevAttach(DevRequest) (DevSession, error) {
	return DevSession{}, protocol.ErrUnavailable
}
func (noLifecycle) DevDetach(string) error           { return protocol.ErrUnavailable }
func (noLifecycle) Bind(BindRequest) error           { return protocol.ErrUnavailable }
func (noLifecycle) Plan(string) (InstallPlan, error) { return InstallPlan{}, protocol.ErrUnavailable }
func (noLifecycle) RemoveForce(string, string, string) ([]string, error) {
	return nil, protocol.ErrUnavailable
}
