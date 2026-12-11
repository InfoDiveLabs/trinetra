package pluginhost

import (
	"fmt"
	"slices"
	"sort"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxRowActions = 8

type rowAction struct {
	plugin.RowAction
	order int
}

// RowHooks decides, from manifests and grants alone, which row actions each row shows, and fills the plugin columns from the cache; it never waits for a plugin.
func (u *UI) RowHooks(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	actions := true
	switch r.Object {
	case "container", "node", "alert", "error":
	case "service", "process":
		actions = false
	default:
		return plugin.RowHooksResult{}, fmt.Errorf("row hooks: unknown object %q", r.Object)
	}
	if len(r.Rows) > protocol.MaxHookRows {
		return plugin.RowHooksResult{}, fmt.Errorf("row hooks: %d rows, limit %d", len(r.Rows), protocol.MaxHookRows)
	}
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return plugin.RowHooksResult{}, protocol.ErrUnavailable
	}
	r.Rows = dedupeRows(r.Rows)
	res := plugin.RowHooksResult{Columns: u.columnsFor(inv, r)}
	if !actions {
		return res, nil
	}
	slot := manifest.Slot(r.Object + ".action")
	rc := &rowCtx{ui: u}
	byRow := map[string][]rowAction{}
	for _, p := range inv.Enabled() {
		for _, a := range u.rowActionsOf(p, slot, r, rc) {
			for _, row := range a.rows {
				byRow[row] = append(byRow[row], rowAction{a.RowAction, a.order})
			}
		}
	}
	for key, list := range byRow {
		sort.Slice(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.order != b.order {
				return a.order < b.order
			}
			if a.PluginID != b.PluginID {
				return a.PluginID < b.PluginID
			}
			return a.SlotID < b.SlotID
		})
		if len(list) > maxRowActions {
			list = list[:maxRowActions]
		}
		if res.Actions == nil {
			res.Actions = map[string][]plugin.RowAction{}
		}
		for _, a := range list {
			res.Actions[key] = append(res.Actions[key], a.RowAction)
		}
	}
	return res, nil
}

type slotRows struct {
	rowAction
	rows []string
}

// rowCtx holds what one RowHooks call reads at most once: the deny list and, only when a grant uses label scope, the labelled containers.
type rowCtx struct {
	ui       *UI
	deny     []string
	denyRead bool
	labelled map[string]bool
	labRead  bool
}

func (c *rowCtx) denied(name string) bool {
	if !c.denyRead {
		c.denyRead = true
		if c.ui.actions != nil && c.ui.actions.d.Deny != nil {
			c.deny = c.ui.actions.d.Deny()
		}
	}
	return globAny(c.deny, name) != ""
}

func (c *rowCtx) isLabelled(name string) bool {
	if !c.labRead {
		c.labRead = true
		if c.ui.labelled != nil {
			c.labelled = c.ui.labelled()
		}
	}
	return c.labelled[name]
}

func dedupeRows(rows []protocol.RowRef) []protocol.RowRef {
	seen := make(map[string]bool, len(rows))
	out := make([]protocol.RowRef, 0, len(rows))
	for _, row := range rows {
		if !seen[row.Key] {
			seen[row.Key] = true
			out = append(out, row)
		}
	}
	return out
}

func (u *UI) rowActionsOf(p plugin.Installed, slot manifest.Slot, r plugin.RowHooksRequest, rc *rowCtx) []slotRows {
	if major, minor, err := manifest.HostAPIFloor(p.Manifest.HostAPI); err != nil || major < 1 || major == 1 && minor < 5 {
		return nil
	}
	var out []slotRows
	for _, d := range p.Manifest.Contributes.Slots {
		if d.Slot != slot || !p.PlacementGranted("action "+r.Object+" "+d.ActionID()) || !roleOK(r.Role, d.MinRole) {
			continue
		}
		decl, ok := p.Manifest.ActionDecl(d.ActionID())
		if !ok || !roleOK(r.Role, decl.MinRole) {
			continue
		}
		info := manifest.InfoOf(decl.Permission)
		ticketed := decl.Permission != "" && info.Ticketed()
		var granted manifest.PermScope
		if ticketed {
			if r.Role != manifest.RoleAdmin || u.actions == nil {
				continue
			}
			sc, ok, _ := u.actions.Grant(p.ID)
			if g, has := sc.Perms[decl.Permission]; !ok || !has || !rowVerbGranted(info, decl.Verb, g) {
				continue
			} else {
				granted = g
			}
		}
		sr := slotRows{rowAction: rowAction{plugin.RowAction{PluginID: p.ID, PluginName: p.Manifest.Name, SlotID: d.ID, ActionID: decl.ID,
			Label: decl.Label, Mutating: decl.Mutating, Ticketed: ticketed}, d.SortOrder()}}
		for _, row := range r.Rows {
			if !protocol.ValidRowKey(row.Key) || len(d.States) > 0 && !slices.Contains(d.States, row.State) {
				continue
			}
			if ticketed && !rowTargetOK(r.Object, info, granted, row.Key, rc) {
				continue
			}
			sr.rows = append(sr.rows, row.Key)
		}
		if len(sr.rows) > 0 {
			out = append(out, sr)
		}
	}
	return out
}

func rowVerbGranted(info manifest.PermInfo, verb string, g manifest.PermScope) bool {
	return len(info.Verbs) == 0 || slices.Contains(info.Verbs, verb) && g.AllowsVerb(verb)
}

func rowTargetOK(object string, info manifest.PermInfo, g manifest.PermScope, key string, rc *rowCtx) bool {
	if info.Targets == "" {
		return true
	}
	if object != "container" || info.Targets != "containers" {
		return false
	}
	if rc.denied(key) {
		return false
	}
	if manifest.TargetMatch(g.Targets, key, false) {
		return true
	}
	return slices.Contains(g.Targets, "label") && manifest.TargetMatch(g.Targets, key, rc.isLabelled(key))
}
