package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	rowHooksWait    = 300 * time.Millisecond
	rowInlineMax    = 2
	rowActionsMax   = 8
	rowColumnsMax   = 4
	rowHooksWarnGap = time.Minute
	// rowRefuseMax bounds the refusal checks one table render makes; a row past it is decided by the dialog on click.
	rowRefuseMax = 40
)

type rowCellView struct {
	ID, Label, Class string
	Cell             cellView
	OOB              bool
}

type rowColumnView struct {
	Title, Plugin, Class string
	Failing              bool
}

type rowHookRow struct {
	Cells        []rowCellView
	Inline, More []ActionView
	HasActions   bool
}

// rowHooksView is what plugins add to one core table: extra columns, an actions cell, and the per-row content for both.
type rowHooksView struct {
	Columns    []rowColumnView
	HasActions bool
	Refresh    string
	Reload     string
	// Failed is set when the plugin manager errored or was too slow; the zero view then means "unknown", not "no hooks".
	Failed bool
	sig    string
	object string
	rows   map[string]rowHookRow
}

// Row returns the plugin cells and actions for one row key; a key with nothing gets em-dash cells.
func (v rowHooksView) Row(key string) rowHookRow {
	if row, ok := v.rows[key]; ok {
		return row
	}
	row := rowHookRow{HasActions: v.HasActions}
	for i, c := range v.Columns {
		row.Cells = append(row.Cells, rowCellView{ID: rowCellID(v.object, key, i), Label: c.Title, Class: c.Class, Cell: cellView{Empty: true}})
	}
	return row
}

// Span is the colspan of a full-width row in a table that has base core columns.
func (v rowHooksView) Span(base int) int {
	n := base + len(v.Columns)
	if v.HasActions {
		n++
	}
	return n
}

// Sig names the plugin columns (their count and a hash of their titles) and whether an actions column is present; a poll compares it with the page's to see that the header still fits the rows.
func (v rowHooksView) Sig() string {
	if v.sig != "" {
		return v.sig
	}
	var sig string
	if len(v.Columns) > 0 {
		h := sha256.New()
		for _, c := range v.Columns {
			h.Write([]byte(c.Plugin + "\x00" + c.Title + "\x00" + c.Class + "\x00"))
		}
		sig = strconv.Itoa(len(v.Columns)) + "." + hex.EncodeToString(h.Sum(nil)[:6])
	}
	if v.HasActions {
		sig += "a"
	}
	return sig
}

// padded is a view of empty plugin cells with the layout the page was drawn with, so a poll that cannot reach the plugins still swaps in fresh core rows under the same header.
func padded(page string) rowHooksView {
	cols, acts := strings.CutSuffix(page, "a")
	v := rowHooksView{HasActions: acts, sig: page}
	if n, _, ok := strings.Cut(cols, "."); ok {
		for range min(atoiOr(n, 0), rowColumnsMax) {
			v.Columns = append(v.Columns, rowColumnView{Title: "Plugin"})
		}
	}
	return v
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// forPoll reconciles a poll's hooks with the signature the page was drawn with. It never withholds core rows: when the plugins failed or the column set changed it returns the page's layout padded with empty cells, and changed reports a real change of the set.
func (v rowHooksView) forPoll(page string) (out rowHooksView, changed bool) {
	if v.Failed {
		return padded(page), false
	}
	pageCols, pageActs := strings.CutSuffix(page, "a")
	curCols, curActs := strings.CutSuffix(v.Sig(), "a")
	if pageCols != curCols || curActs && !pageActs {
		return padded(page), true
	}
	if pageActs && !curActs {
		v.HasActions = true
		for k, hr := range v.rows {
			hr.HasActions = true
			v.rows[k] = hr
		}
	}
	return v, false
}

func rowCellID(object, key string, col int) string {
	h := sha256.Sum256([]byte(key))
	return "rc-" + object + "-" + hex.EncodeToString(h[:6]) + "-" + strconv.Itoa(col)
}

var rowHooksWarnedAt atomic.Int64

func warnRowHooks(object string, err error) {
	now := time.Now().UnixNano()
	last := rowHooksWarnedAt.Load()
	if now-last < int64(rowHooksWarnGap) || !rowHooksWarnedAt.CompareAndSwap(last, now) {
		return
	}
	webLog.Warnf("web: plugin row hooks for %s: %v", object, err)
}

var errRowHooksPanicked = errors.New("row hooks panicked")

// rowHooksFor asks the plugin manager what plugins add to rows of one core table; on any error it returns the zero value and the table renders as core alone.
func rowHooksFor(r *http.Request, d Deps, object string, rows []protocol.RowRef) rowHooksView {
	return rowHooksAt(r, d, pluginNodeID(r), object, rows)
}

// rowHooksLocal is rowHooksFor for tables of data the master itself holds, whatever node the page is scoped to.
func rowHooksLocal(r *http.Request, d Deps, object string, rows []protocol.RowRef) rowHooksView {
	return rowHooksAt(r, d, "", object, rows)
}

func rowHooksAt(r *http.Request, d Deps, node, object string, rows []protocol.RowRef) rowHooksView {
	m := pluginManager(d)
	role := manifest.Role(currentRole(r))
	if m == nil || len(rows) == 0 || manifest.RoleRank(role) == 0 {
		return rowHooksView{}
	}
	req := plugin.RowHooksRequest{Node: node, Object: object, Rows: rows, Role: role}
	type result struct {
		res plugin.RowHooksResult
		err error
	}
	ch := make(chan result, 1)
	safego.Once("web", func(context.Context) {
		out := result{err: errRowHooksPanicked}
		defer func() { ch <- out }()
		out.res, out.err = m.RowHooks(req)
	})
	t := time.NewTimer(rowHooksWait)
	defer t.Stop()
	var out result
	select {
	case out = <-ch:
	case <-t.C:
		warnRowHooks(object, errors.New("no answer in time"))
		return rowHooksView{Failed: true}
	}
	if out.err != nil {
		if !errors.Is(out.err, protocol.ErrUnavailable) {
			warnRowHooks(object, out.err)
		}
		return rowHooksView{Failed: true}
	}
	return buildRowHooks(r, d, m, node, object, rows, out.res, role)
}

func buildRowHooks(r *http.Request, d Deps, m plugin.Manager, node, object string, rows []protocol.RowRef, res plugin.RowHooksResult, role manifest.Role) rowHooksView {
	v := rowHooksView{object: object, rows: map[string]rowHookRow{}}
	statuses := map[string]*plugin.Status{}
	status := func(id string) *plugin.Status {
		if st, ok := statuses[id]; ok {
			return st
		}
		var out *plugin.Status
		if st, err := m.Get(id); err == nil {
			out = &st
		}
		statuses[id] = out
		return out
	}
	prefix := nodeFrom(r).Prefix
	type colData struct {
		st    *plugin.Status
		c     plugin.RowColumn
		title string
	}
	var cols []colData
	cold := false
	for _, c := range res.Columns {
		st := status(c.PluginID)
		if st == nil {
			continue
		}
		if len(cols) == rowColumnsMax {
			warnRowHooks(object, errors.New("more than 4 plugin columns; the rest are dropped"))
			continue
		}
		title := pluginText(c.PluginID, c.SlotID, "column title", c.Title, c.SlotID)
		cv := rowColumnView{Title: title, Failing: c.Failing, Plugin: pluginText(c.PluginID, c.SlotID, "name", st.Manifest.Name, c.PluginID)}
		switch c.Align {
		case "end":
			cv.Class = "num"
		case "center":
			cv.Class = "pw-center"
		}
		v.Columns = append(v.Columns, cv)
		cols = append(cols, colData{st: st, c: c, title: title})
		cold = cold || len(c.Cells) == 0 && !c.Failing
	}
	if len(cols) > 0 && rowCellsObject(object) {
		v.Reload = nodeHref(prefix, "/plugins/rowcells?object="+url.QueryEscape(object))
		if cold {
			v.Refresh = v.Reload
		}
	}

	var nodeName string
	if object == "container" {
		nodeName = hostNameFor(r, d)
	}
	var refuse []refuseItem
	for _, row := range rows {
		hr := rowHookRow{}
		for i, c := range cols {
			cell := cellView{Empty: true}
			if raw, ok := c.c.Cells[row.Key]; ok {
				raw.Meter = nil
				raw.Text = pluginTextMax(c.c.PluginID, c.c.SlotID, "cell text", raw.Text, "", protocol.MaxRowCellText)
				if raw.Valid(true) == nil {
					cell = newCellView(raw, *c.st, prefix)
				}
			}
			hr.Cells = append(hr.Cells, rowCellView{ID: rowCellID(object, row.Key, i), Label: v.Columns[i].Title, Class: v.Columns[i].Class, Cell: cell})
		}
		if object == "container" || object == "node" || object == "error" || object == "alert" {
			seen := map[string]bool{}
			var views []ActionView
			for _, ra := range res.Actions[row.Key] {
				st := status(ra.PluginID)
				if st == nil || seen[ra.PluginID+"\x00"+ra.ActionID] || len(views) == rowActionsMax {
					continue
				}
				decl, ok := st.Manifest.ActionDecl(ra.ActionID)
				if !ok || !mayRun(decl, role) {
					continue
				}
				seen[ra.PluginID+"\x00"+ra.ActionID] = true
				views = append(views, newActionView(*st, ra.ActionID, rowActionParams(object, row), widgetCtx{Node: node, Container: rowContainer(object, row.Key), Role: role, NodeName: nodeName}))
			}
			if object == "container" && row.State == "created" {
				for i := range views {
					if len(refuse) < rowRefuseMax {
						refuse = append(refuse, refuseItem{container: row.Key, b: &views[i], short: true})
					}
				}
			}
			hr.Inline, hr.More = views, nil
			if len(views) > rowInlineMax {
				hr.Inline, hr.More = views[:rowInlineMax], views[rowInlineMax:]
			}
			v.HasActions = v.HasActions || len(views) > 0
		}
		v.rows[row.Key] = hr
	}
	markRefusedAll(m, refuse)
	for k, hr := range v.rows {
		hr.HasActions = v.HasActions
		v.rows[k] = hr
	}
	return v
}

func rowActionParams(object string, row protocol.RowRef) map[string]string {
	params := map[string]string{"target": row.Key}
	if object == "error" && row.Origin != "" {
		params["origin"] = row.Origin
	}
	return params
}

func rowContainer(object, key string) string {
	if object == "container" {
		return key
	}
	return ""
}

func rowCellsObject(object string) bool {
	return object == "container" || object == "service" || object == "process" || object == "error" || object == "alert"
}

// monitoringRowRefs lists the rows of one Monitoring table as row hooks see them.
func monitoringRowRefs(view MonitoringView, object string) []protocol.RowRef {
	var out []protocol.RowRef
	switch object {
	case "container":
		for _, c := range view.Containers {
			out = append(out, protocol.RowRef{Key: c.Name, State: c.State, Name: c.Name})
		}
	case "service":
		for _, u := range view.Units {
			out = append(out, protocol.RowRef{Key: u.Name, State: u.Active, Name: u.Name})
		}
	case "process":
		for _, p := range view.Processes {
			out = append(out, protocol.RowRef{Key: p.RowKey(), State: p.State, Name: p.Name})
		}
	}
	return out
}

// pluginRowCellsHandler answers with the plugin column cells of one Monitoring table as out-of-band swaps.
func pluginRowCellsHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		object := q.Get("object")
		if !rowCellsObject(object) {
			http.Error(w, "unknown object", http.StatusBadRequest)
			return
		}
		if object == "error" {
			errorRowCells(w, r, d)
			return
		}
		if object == "alert" {
			rows := alertRowRefs(activeAlertsViaAPI(r, d))
			var hooks rowHooksView
			if nodeConnectedFor(r) {
				hooks = rowHooksFor(r, d, "alert", rows)
			}
			writeRowCells(w, hooks, rows)
			return
		}
		keys := q["keys"]
		want := map[string]bool{}
		for _, k := range keys {
			if !protocol.ValidRowKey(k) || len(want) == protocol.MaxHookRows {
				http.Error(w, "bad keys", http.StatusBadRequest)
				return
			}
			want[k] = true
		}
		var view MonitoringView
		if api := apiFor(r, d); api != nil {
			if v, err := api.Monitoring(); err == nil {
				view = v
			}
		}
		rows := monitoringRowRefs(view, object)
		if len(want) > 0 {
			kept := rows[:0:0]
			for _, row := range rows {
				if want[row.Key] {
					kept = append(kept, row)
				}
			}
			rows = kept
		}
		writeRowCells(w, rowHooksFor(r, d, object, rows), rows)
	}
}

func writeRowCells(w http.ResponseWriter, hooks rowHooksView, rows []protocol.RowRef) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if hooks.Refresh != "" {
		w.Header().Set("HX-Trigger", "rowcells-cold")
	}
	var buf template.HTML
	for _, row := range rows {
		for _, c := range hooks.Row(row.Key).Cells {
			c.OOB = true
			buf += execWidgetTemplate("rh-cell", c)
		}
	}
	_, _ = w.Write([]byte(buf))
}

type drawerActionsView struct {
	Src     string
	Buttons []ActionView
	Slots   []template.HTML
}

// drawerActions is the plugin part of a container drawer's Actions row: buttons of host_api 1.5 plugins come from row hooks without calling any plugin, and an older plugin gets a placeholder that asks it for its slot alone.
func drawerActions(r *http.Request, d Deps, offers []plugin.SlotOffer, container, state string) template.HTML {
	m := pluginManager(d)
	if m == nil || !protocol.ValidRowKey(container) {
		return ""
	}
	if len(state) > 32 || !protocol.ValidRowKey(state) {
		state = ""
	}
	v := drawerActionsView{Src: nodeHref(nodeFrom(r).Prefix, "/plugins/slot?"+url.Values{"slot": {string(manifest.SlotContainerAction)}, "container": {container}, "state": {state}}.Encode())}
	hooks := rowHooksFor(r, d, "container", []protocol.RowRef{{Key: container, State: state, Name: container}})
	row := hooks.Row(container)
	v.Buttons = append(append(v.Buttons, row.Inline...), row.More...)
	for i := range v.Buttons {
		v.Buttons[i].Danger = v.Buttons[i].Disruptive
	}
	markRefused(m, container, v.Buttons)

	var legacy []plugin.SlotOffer
	for _, o := range offers {
		if st, err := m.Get(o.PluginID); err == nil && !hostFloor15Status(st) {
			legacy = append(legacy, o)
		}
	}
	for _, o := range legacy {
		v.Slots = append(v.Slots, template.HTML(slotPlaceholder(r, o, container)))
	}
	if len(v.Buttons) == 0 && len(v.Slots) == 0 {
		return ""
	}
	return execWidgetTemplate("pw-actions", v)
}

func hostFloor15Status(st plugin.Status) bool {
	major, minor, err := manifest.HostAPIFloor(st.Manifest.HostAPI)
	return err == nil && (major > 1 || major == 1 && minor >= 5)
}

// refuseItem is one ticketed button to check against one container.
type refuseItem struct {
	container string
	b         *ActionView
	short     bool
}

// markRefused asks, once per ticketed button, whether the node would refuse the action for this container, and disables the buttons it would; a check that fails or runs late leaves the button enabled and the dialog decides on click.
func markRefused(m plugin.Manager, container string, buttons []ActionView) {
	var items []refuseItem
	for i := range buttons {
		items = append(items, refuseItem{container: container, b: &buttons[i]})
	}
	markRefusedAll(m, items)
}

// markRefusedAll runs every check at once under one wait.
func markRefusedAll(m plugin.Manager, items []refuseItem) {
	type answer struct {
		res plugin.ActionRefusalResult
		err error
	}
	answers := make([]chan answer, len(items))
	for i, it := range items {
		if !it.b.Ticketed {
			continue
		}
		ch := make(chan answer, 1)
		answers[i] = ch
		b := *it.b
		safego.Once("web", func(context.Context) {
			a := answer{err: errRowHooksPanicked}
			defer func() { ch <- a }()
			a.res, a.err = m.ActionRefusal(plugin.ActionRefusalRequest{PluginID: b.PluginID, Node: b.Node, Action: b.ID, Container: it.container, Params: map[string]string{"target": it.container}})
		})
	}
	t := time.NewTimer(rowHooksWait)
	defer t.Stop()
	for i, ch := range answers {
		if ch == nil {
			continue
		}
		select {
		case a := <-ch:
			if a.err == nil && a.res.Reason != "" {
				b := items[i].b
				b.Reason = refusalSentence(*b, a.res, items[i].short)
				sum := sha256.Sum256([]byte(items[i].container))
				b.ReasonID = "pwr-" + b.PluginID + "-" + b.ID + "-" + hex.EncodeToString(sum[:4])
			}
		case <-t.C:
			return
		}
	}
}

// refusalSentence says why the node would refuse b; short is the one-line form for a table row, which has no room for the drawer's full sentence.
func refusalSentence(b ActionView, res plugin.ActionRefusalResult, short bool) string {
	if short && res.NeverStarted {
		return "Never started. Start it once with Docker first."
	}
	lead := "Trinetra cannot " + b.Verb + " " + b.Target + " from here: "
	if res.NeverStarted {
		return lead + "Docker reports no network files for a container that has never run, so Trinetra cannot rule out that it shares its own network. Start it once with Docker."
	}
	return lead + pluginText(b.PluginID, b.ID, "protected", res.Reason, "the host refused this target as protected") + "."
}
