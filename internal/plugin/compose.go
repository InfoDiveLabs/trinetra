package plugin

import (
	"errors"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
	"maps"
	"slices"
	"sort"
)

type composed struct {
	Lifecycle
	CatalogSource
	ui    UI
	fleet FleetOps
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

// relayColumnRows is how many rows one relayed column request covers, so that a plugin's answer stays well under the relay frame.
const relayColumnRows = 100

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
	rows := r.Rows
	noActions := remote && (r.Object == "service" || r.Object == "process")
	for first := true; !noActions && (first || len(rows) > 0); first = false {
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
	if remote {
		r.Part = PartColumns
		out.Columns = m.remoteColumns(r)
	}
	return out, nil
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

// remoteColumns asks r.Node for each column plugin in turn, relayColumnRows rows at a time, and keeps at most maxRelayColumns; a plugin whose request fails shows as failing and the others are unaffected.
func (m *composed) remoteColumns(r RowHooksRequest) []RowColumn {
	if m.fleet == nil || len(r.Rows) == 0 {
		return nil
	}
	offers, err := m.fleet.RelaySlots(r.Node, manifest.Slot(r.Object+".column"))
	if err != nil {
		return nil
	}
	sort.SliceStable(offers, func(i, j int) bool { return OfferLess(offers[i], offers[j]) })
	var plugins []string
	for _, o := range offers {
		if !slices.Contains(plugins, o.PluginID) {
			plugins = append(plugins, o.PluginID)
		}
	}
	var cols []RowColumn
	for _, id := range plugins {
		if len(cols) >= maxRelayColumns {
			break
		}
		var mine []RowColumn
		failed, unavailable := false, false
		for rows := r.Rows; len(rows) > 0 && !failed; {
			n := min(len(rows), relayColumnRows)
			req := r
			req.PluginID, req.Rows, rows = id, rows[:n], rows[n:]
			res, err := m.fleet.RelayRowHooks(req)
			switch {
			case errors.Is(err, protocol.ErrUnavailable):
				failed, unavailable = true, true
				continue
			case err != nil:
				failed = true
				continue
			}
			for _, c := range res.Columns {
				mergeColumn(&mine, c)
			}
		}
		if unavailable {
			continue
		}
		if failed {
			for _, o := range offers {
				if o.PluginID == id {
					mergeColumn(&mine, RowColumn{PluginID: id, PluginName: o.PluginName, SlotID: o.SlotID, Title: o.Title, Failing: true})
				}
			}
		}
		cols = append(cols, mine...)
	}
	return cols[:min(len(cols), maxRelayColumns)]
}

const maxRelayColumns = 4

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
