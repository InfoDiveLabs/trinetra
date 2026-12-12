package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	maxPluginColumns = 4
	maxStatValue     = 12
	maxStatText      = 120
	maxCellHref      = 512
)

type slotChoice struct {
	p plugin.Installed
	d manifest.SlotDecl
}

func hostFloor15(p plugin.Installed) bool {
	major, minor, err := manifest.HostAPIFloor(p.Manifest.HostAPI)
	return err == nil && (major > 1 || major == 1 && minor >= 5)
}

func choiceLess(a, b slotChoice) bool {
	if oa, ob := a.d.SortOrder(), b.d.SortOrder(); oa != ob {
		return oa < ob
	}
	if a.p.ID != b.p.ID {
		return a.p.ID < b.p.ID
	}
	return a.d.ID < b.d.ID
}

// pick sorts the choices by order, plugin and slot id and keeps at most limit, logging each one it drops.
func (u *UI) pick(cs []slotChoice, limit int, what string) []slotChoice {
	sort.Slice(cs, func(i, j int) bool { return choiceLess(cs[i], cs[j]) })
	if len(cs) <= limit {
		return cs
	}
	for _, c := range cs[limit:] {
		u.rows.logOnce(what+" "+c.p.ID+" "+c.d.ID, "plugin %s: %s %s dropped, over the limit of %d", c.p.ID, what, c.d.ID, limit)
	}
	return cs[:limit]
}

// columnsFor returns the plugin columns for r.Rows from the cache, and starts the refreshes that are due.
func (u *UI) columnsFor(inv plugin.Inventory, r plugin.RowHooksRequest) []plugin.RowColumn {
	if plugin.IsLocalNode(r.Node) {
		r.Node = ""
	}
	slot := manifest.Slot(r.Object + ".column")
	perm := manifest.ColumnReadPerm(slot)
	if perm == "" {
		return nil
	}
	var keys []string
	var refs []protocol.RowRef
	for _, row := range r.Rows {
		if protocol.ValidRowKey(row.Key) {
			keys = append(keys, row.Key)
			refs = append(refs, row)
		}
	}
	var cs []slotChoice
	for _, p := range inv.Enabled() {
		if !hostFloor15(p) || len(manifest.Missing(p.Granted, []manifest.Permission{perm})) > 0 {
			continue
		}
		if r.PluginID != "" && p.ID != r.PluginID {
			continue
		}
		for _, d := range p.Manifest.Contributes.Slots {
			if d.Slot == slot && p.PlacementGranted("column "+r.Object+" "+d.ID) && roleOK(r.Role, d.MinRole) {
				cs = append(cs, slotChoice{p, d})
			}
		}
	}
	var out []plugin.RowColumn
	for _, c := range u.pick(cs, maxPluginColumns, "column") {
		k := rowKey{plugin: c.p.ID, slotID: c.d.ID, slot: slot, node: r.Node, role: r.Role}
		lk := u.rows.cells(k, keys)
		if lk.start {
			req := protocol.RowsRequest{Slot: slot, SlotID: c.d.ID, Node: r.Node, Rows: slices.Clone(refs[:min(len(refs), protocol.MaxHookRows)]), Role: r.Role}
			m := c.p.Manifest
			safego.Once("plugins:rows", func(ctx context.Context) { u.refreshColumn(ctx, k, lk, m, req) })
		}
		out = append(out, plugin.RowColumn{PluginID: c.p.ID, PluginName: c.p.Manifest.Name, SlotID: c.d.ID, Title: c.d.Title, Align: c.d.Align,
			Cells: lk.cells, Failing: lk.failing})
	}
	return out
}

func (u *UI) refreshColumn(ctx context.Context, k rowKey, lk rowLookup, m manifest.Manifest, req protocol.RowsRequest) {
	done := false
	defer func() {
		if !done {
			u.rows.failed(k, lk.e, lk.gen, errors.New("refresh panicked"))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, protocol.RenderRowsTimeout)
	defer cancel()
	res, err := u.caller.RenderRows(ctx, k.plugin, req)
	if err == nil {
		res = clipCells(res)
		err = protocol.CheckRowsResult(req, res)
	}
	done = true
	if err != nil {
		u.rows.refreshed(k, lk.e, lk.gen, err)
		return
	}
	asked := make([]string, len(req.Rows))
	for i, r := range req.Rows {
		asked[i] = r.Key
	}
	cells := make(map[string]protocol.Cell, len(res.Cells))
	for key, c := range res.Cells {
		if badCell(c, m) {
			c = protocol.Cell{Empty: true}
		}
		cells[key] = c
	}
	u.rows.storeCells(k, lk.e, lk.gen, asked, cells)
}

// clipCells shortens each over-long cell text to MaxRowCellText bytes on a rune boundary, so one cell never fails the column.
func clipCells(res protocol.RowsResult) protocol.RowsResult {
	var out map[string]protocol.Cell
	for k, c := range res.Cells {
		if len(c.Text) <= protocol.MaxRowCellText {
			continue
		}
		if out == nil {
			out = maps.Clone(res.Cells)
		}
		cut := protocol.MaxRowCellText - len("…")
		for cut > 0 && !utf8.RuneStart(c.Text[cut]) {
			cut--
		}
		c.Text = c.Text[:cut] + "…"
		out[k] = c
	}
	if out != nil {
		res.Cells = out
	}
	return res
}

// badCell reports whether a row cell must be blanked: unsafe text, or a link that is oversize or not allowed.
func badCell(c protocol.Cell, m manifest.Manifest) bool {
	if plugin.HasBidiOrC1(c.Text) || strings.ContainsFunc(c.Text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return true
	}
	return c.Href != "" && (len(c.Href) > maxCellHref || plugin.CheckRef(c.Href, m) != nil)
}

// StatTiles returns every granted dashboard stat tile from the cache (the web applies the user's choice and the row cap), and starts the refreshes that are due; a tile with no cached value is absent.
func (u *UI) StatTiles(role manifest.Role) ([]plugin.StatTile, error) {
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return nil, protocol.ErrUnavailable
	}
	var cs []slotChoice
	for _, p := range inv.Enabled() {
		if !hostFloor15(p) {
			continue
		}
		for _, d := range p.Manifest.Contributes.Slots {
			if d.Slot == manifest.SlotDashboardStat && p.PlacementGranted("stat dashboard "+d.ID) && roleOK(role, d.MinRole) {
				cs = append(cs, slotChoice{p, d})
			}
		}
	}
	var out []plugin.StatTile
	sort.Slice(cs, func(i, j int) bool { return choiceLess(cs[i], cs[j]) })
	for _, c := range cs {
		k := rowKey{plugin: c.p.ID, slotID: c.d.ID, slot: manifest.SlotDashboardStat, role: role}
		tile, _, start, gen, e := u.rows.stat(k)
		if start {
			m := c.p.Manifest
			safego.Once("plugins:stat", func(ctx context.Context) { u.refreshStat(ctx, k, e, gen, m, role) })
		}
		if tile != nil {
			out = append(out, plugin.StatTile{PluginID: c.p.ID, PluginName: c.p.Manifest.Name, SlotID: c.d.ID, Title: c.d.Title, Stat: *tile})
		}
	}
	return out, nil
}

func (u *UI) refreshStat(ctx context.Context, k rowKey, e *rowEntry, gen uint64, m manifest.Manifest, role manifest.Role) {
	done := false
	defer func() {
		if !done {
			u.rows.failed(k, e, gen, errors.New("refresh panicked"))
		}
	}()
	res, err := u.caller.RenderSlot(ctx, k.plugin, protocol.SlotRequest{Slot: k.slot, SlotID: k.slotID, User: protocol.UserContext{Role: role}})
	var tile *protocol.StatWidget
	if err == nil {
		tile, err = checkStat(res, m)
	}
	done = true
	if err != nil {
		u.rows.refreshed(k, e, gen, err)
		return
	}
	u.rows.storeStat(k, e, gen, tile)
}

// checkStat accepts no widgets (no tile) or exactly one stat widget the host can show.
func checkStat(res protocol.RenderResult, m manifest.Manifest) (*protocol.StatWidget, error) {
	switch len(res.Widgets) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("stat: %d widgets, want one", len(res.Widgets))
	}
	w := res.Widgets[0]
	if w.Kind != protocol.WidgetStat || w.Stat == nil {
		return nil, fmt.Errorf("stat: widget is %q, want stat", w.Kind)
	}
	s := *w.Stat
	if s.Value == "" || utf8.RuneCountInString(s.Value) > maxStatValue {
		return nil, fmt.Errorf("stat: value must be 1 to %d characters", maxStatValue)
	}
	if len(s.Unit) > maxStatText || len(s.Hint) > maxStatText {
		return nil, errors.New("stat: unit or hint too long")
	}
	switch s.Tone {
	case "", "ok", "warn", "crit":
	default:
		return nil, fmt.Errorf("stat: unknown tone %q", s.Tone)
	}
	if plugin.HasBidiOrC1(s.Value) || plugin.HasBidiOrC1(s.Unit) || plugin.HasBidiOrC1(s.Hint) || strings.ContainsFunc(s.Value+s.Unit+s.Hint, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, errors.New("stat: text has control characters")
	}
	if s.Href != "" {
		if err := plugin.CheckRef(s.Href, m); err != nil {
			return nil, fmt.Errorf("stat: href: %w", err)
		}
	}
	return &s, nil
}
