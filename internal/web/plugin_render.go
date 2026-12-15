package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const slotWebDeadline = protocol.RenderSlotTimeout + 500*time.Millisecond

type kvPair struct{ K, V string }

type ActionView struct {
	PluginID      string
	PluginName    string
	PluginVersion string
	Trust         string
	ID            string
	Label         string
	Confirm       string
	Mutating      bool
	Params        []kvPair
	Node          string
	Container     string
	CSRF          string
	Ticketed      bool
	Critical      bool
	Disruptive    bool
	Danger        bool
	Denied        bool
	Needs         manifest.Role
	Perm          string
	Verb          string
	Target        string
	NodeName      string
	Nonce         string
	ConfirmHref   string
	Reason        string
	ReasonID      string
	RowTarget     string
}

type fieldView struct {
	Name, Label, Type, Value string
	Options                  []string
	Required, Checked        bool
}

type formView struct {
	ActionView
	Submit string
	Fields []fieldView
}

type statusItemView struct {
	Name, Detail, Led string
}

type widgetView struct {
	Kind       string
	Title      string
	ChartID    string
	Metrics    string
	Labels     string
	Range      string
	Unit       string
	Stat       *protocol.StatWidget
	StatTone   string
	StatLink   resolvedRef
	Table      *tableView
	KV         []protocol.KV
	LogText    string
	Form       *formView
	Action     *ActionView
	TextHTML   template.HTML
	TextPlain  string
	TextFormat string
	Items      []statusItemView
	LinkText   string
	Links      []linkView
}

type linkView struct {
	Label, Href, Host string
	External          bool
}

// cellView is one typed cell; pw-cell renders it in plugin tables and core row columns.
type cellView struct {
	Text, Tone, Pct, Href, Host   string
	Badge, Empty, Meter, External bool
}

type tdView struct {
	Cell               cellView
	Text, Label, Class string
	Labeled            bool
}

type colView struct{ Label, Class string }

type tableRowView struct {
	Cells   []tdView
	More    []tdView
	Actions []ActionView
}

type tableView struct {
	Typed, Cards, Actions bool
	Columns               []colView
	Rows                  []tableRowView
}

// slotItem is one card in a slot: a refusal, a single widget, or consecutive widgets sharing a group.
type slotItem struct {
	Refused *refusal
	Class   string
	Title   string
	Group   bool
	Members []widgetView
}

type slotView struct {
	PluginID, Src string
	Items         []slotItem
}

type errorCardView struct {
	Name  string
	Class string
}

var (
	widgetTmplOnce sync.Once
	widgetTmpl     *template.Template
	widgetTmplErr  error
)

func widgetTemplates() (*template.Template, error) {
	widgetTmplOnce.Do(func() {
		widgetTmpl, widgetTmplErr = template.New("plugin_widgets.html").Funcs(funcMap).ParseFS(templatesFS, "templates/plugin_widgets.html", "templates/plugin_confirm.html", "templates/plugin_rowhooks.html")
	})
	return widgetTmpl, widgetTmplErr
}

func execWidgetTemplate(name string, data any) template.HTML {
	t, err := widgetTemplates()
	if err != nil {
		webLog.Errorf("web: plugin widget templates: %v", err)
		return ""
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		webLog.Errorf("web: plugin widget template %s: %v", name, err)
		return ""
	}
	return template.HTML(buf.String())
}

var errRenderPanicked = errors.New("render panicked")

func errorCard(name, class string) template.HTML {
	return execWidgetTemplate("pw-error", errorCardView{Name: name, Class: class})
}

func isNotRunning(err error) bool {
	return errors.Is(err, protocol.ErrNotRunning) || errors.Is(err, protocol.ErrNotFound) || errors.Is(err, protocol.ErrUnavailable)
}

// renderSlot fetches, validates and renders one slot; any failure yields the error card for that slot only.
// empty reports a successful render with zero widgets, and state is the plugin's declared state.
func renderSlot(ctx context.Context, d Deps, r *http.Request, req plugin.UIRequest) (html template.HTML, empty bool, state string) {
	name := req.PluginID
	var mgr plugin.Manager
	if d.Plugins != nil {
		mgr = d.Plugins()
	}
	if mgr == nil {
		return errorCard(name, "is not running"), false, ""
	}
	st, err := mgr.Get(req.PluginID)
	if err != nil {
		webLog.Warnf("web: plugin %s slot %s: %v", req.PluginID, req.Request.SlotID, err)
		return errorCard(name, "is not running"), false, ""
	}
	if st.Manifest.Name != "" {
		name = pluginText(st.ID, req.Request.SlotID, "name", st.Manifest.Name, st.ID)
	}
	if req.Request.User.Name == "" {
		if u, ok := userFromContext(r); ok {
			req.Request.User = protocol.UserContext{Name: u.Name, Role: manifest.Role(u.Role)}
		}
	}
	if req.Node != "" {
		req.Request.Context.Node = req.Node
	}

	ctx, cancel := context.WithTimeout(ctx, slotWebDeadline)
	defer cancel()
	type result struct {
		res protocol.RenderResult
		err error
	}
	ch := make(chan result, 1)
	safego.Once("web", func(context.Context) {
		out := result{err: errRenderPanicked}
		defer func() { ch <- out }()
		out.res, out.err = mgr.RenderSlot(req)
	})
	var out result
	select {
	case out = <-ch:
	case <-ctx.Done():
		webLog.Warnf("web: plugin %s slot %s: web deadline exceeded", req.PluginID, req.Request.SlotID)
		return errorCard(name, "timed out"), false, ""
	}
	if out.err != nil {
		webLog.Warnf("web: plugin %s slot %s: %v", req.PluginID, req.Request.SlotID, out.err)
		switch {
		case errors.Is(out.err, protocol.ErrDeadline) || errors.Is(out.err, context.DeadlineExceeded):
			return errorCard(name, "timed out"), false, ""
		case isNotRunning(out.err):
			return errorCard(name, "is not running"), false, ""
		}
		return errorCard(name, "failed"), false, ""
	}
	refused, err := validateView(out.res, st)
	if err != nil {
		webLog.Warnf("web: plugin %s slot %s: invalid view: %v", req.PluginID, req.Request.SlotID, err)
		return errorCard(name, "returned an invalid view"), false, ""
	}
	if len(out.res.Widgets) == 0 {
		return "", true, out.res.State
	}
	for i := range out.res.Widgets {
		if why, ok := refused[i]; ok {
			webLog.Warnf("web: plugin %s slot %s: widget %d refused: %s", req.PluginID, req.Request.SlotID, i, why)
		}
	}
	csrf := ""
	if sess, ok := sessionFromContext(r); ok {
		csrf = sess.CSRF
	}
	decl, _ := st.Manifest.SlotDecl(req.Request.Slot, req.Request.SlotID)
	q := url.Values{"slot": {string(req.Request.Slot)}, "plugin": {req.PluginID}, "slot_id": {req.Request.SlotID}}
	if c := req.Request.Context.Container; c != "" {
		q.Set("container", c)
	}
	if req.Request.Slot == manifest.SlotNavPage {
		for k, v := range req.Request.Context.Params {
			if len(req.Request.Context.Params) == 1 && protocol.ValidPageParam(k, v) {
				q.Set("pk", k)
				q.Set("pv", v)
			}
		}
	}
	return renderWidgets(st, out.res.Widgets, widgetCtx{
		CSRF: csrf, Node: req.Node, Container: req.Request.Context.Container, Role: manifest.Role(currentRole(r)), NodeName: hostNameFor(r, d),
		IDPrefix: "pc-" + req.PluginID + "-" + req.Request.SlotID, Refused: refused,
		SlotTitle: decl.Title, PluginName: st.Manifest.Name, NodePrefix: nodeFrom(r).Prefix,
		Src: nodeHref(nodeFrom(r).Prefix, "/plugins/slot?"+q.Encode()),
	}), false, out.res.State
}

type widgetCtx struct {
	CSRF, Node, Container, IDPrefix, NodeName string
	SlotTitle, PluginName, NodePrefix, Src    string
	Role                                      manifest.Role
	Refused                                   map[int]refusal
}

// shownTitle drops a widget title that repeats the slot title or the plugin name.
func (c widgetCtx) shownTitle(t string) string {
	if t != "" && (strings.EqualFold(t, c.SlotTitle) || strings.EqualFold(t, c.PluginName)) {
		return ""
	}
	return t
}

// nodeDisplayName is the roster name of a relayed node id, or the host's own name when node is empty.
func nodeDisplayName(r *http.Request, d Deps, node string) string {
	if node == "" {
		return hostNameFor(r, d)
	}
	_, nodes := resolveMasterAndNodes(r, d)
	if n, ok := findNode(nodes, node); ok && n.Name != "" {
		return n.Name
	}
	return node
}

// hostNameFor is the name an admin types to confirm a critical action on the node r is scoped to.
func hostNameFor(r *http.Request, d Deps) string {
	if ns := nodeFrom(r); !ns.Self && ns.Name != "" {
		return ns.Name
	}
	if d.Cfg == nil {
		return ""
	}
	return d.Cfg().ServerName()
}

// actionTarget resolves what an action acts on exactly as the daemon does when it mints the ticket.
func actionTarget(info manifest.PermInfo, container string, params map[string]string) string {
	t := container
	if t == "" {
		t = params["target"]
	}
	if t == "" || info.Targets == "" && params["target"] == "" {
		t = "host"
	}
	return t
}

func renderWidgets(st plugin.Status, ws []protocol.Widget, c widgetCtx) template.HTML {
	sv := slotView{PluginID: st.ID, Src: c.Src}
	group := ""
	for i, w := range ws {
		if why, ok := c.Refused[i]; ok {
			sv.Items = append(sv.Items, slotItem{Refused: &why})
			group = ""
			continue
		}
		v := buildWidgetView(st, w, c, i)
		if w.Group != "" && w.Group == group {
			last := &sv.Items[len(sv.Items)-1]
			last.Members = append(last.Members, v)
			continue
		}
		group = w.Group
		sv.Items = append(sv.Items, slotItem{Class: widgetClass(w.Variant), Title: v.Title, Members: []widgetView{v}})
	}
	for i := range sv.Items {
		it := &sv.Items[i]
		switch {
		case it.Refused != nil:
		case len(it.Members) > 1:
			it.Group, it.Class = true, it.Class+" pw-group"
		default:
			it.Class += " pw-" + it.Members[0].Kind
		}
	}
	return execWidgetTemplate("pw-slot", sv)
}

func widgetClass(variant string) string {
	switch variant {
	case "bare":
		return "plugin-widget pw-bare"
	case "compact":
		return "panel plugin-widget pw-compact"
	}
	return "panel plugin-widget"
}

func newActionView(st plugin.Status, id string, params map[string]string, c widgetCtx) ActionView {
	decl, _ := st.Manifest.ActionDecl(id)
	av := ActionView{
		PluginID: st.ID, PluginName: pluginText(st.ID, id, "name", st.Manifest.Name, st.ID), PluginVersion: st.Version, Trust: string(st.Trust),
		ID: id, Label: pluginText(st.ID, id, "label", decl.Label, id), Confirm: pluginText(st.ID, id, "confirm", decl.Confirm, id),
		Mutating: decl.Mutating, Node: c.Node, Container: c.Container, CSRF: c.CSRF, Denied: !mayRun(decl, c.Role), Needs: decl.MinRole,
	}
	if info := manifest.InfoOf(decl.Permission); decl.Permission != "" && info.Ticketed() {
		av.Ticketed, av.Critical, av.Needs = true, info.Tier == manifest.TierCritical, manifest.RoleAdmin
		av.Perm, av.Verb, av.NodeName = string(decl.Permission), decl.Verb, c.NodeName
		av.Target = actionTarget(info, c.Container, params)
		av.Disruptive = av.Critical || isDisruptive(decl.Permission, decl.Verb)
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		av.Params = append(av.Params, kvPair{k, params[k]})
	}
	av.ConfirmHref = confirmHref(av)
	return av
}

// disruptiveVerbs are the host-owned verbs that stop or interrupt something, per permission; their buttons use the danger style.
var disruptiveVerbs = map[manifest.Permission][]string{
	manifest.PermDockerControl:  {"stop", "restart", "kill"},
	manifest.PermSystemdControl: {"stop", "restart", "disable"},
	manifest.PermProcSignal:     {"TERM", "KILL", "HUP"},
}

func isDisruptive(p manifest.Permission, verb string) bool {
	return slices.Contains(disruptiveVerbs[p], verb)
}

var pastVerbs = map[string]string{
	"start": "Started", "stop": "Stopped", "restart": "Restarted", "pause": "Paused", "unpause": "Resumed", "kill": "Killed",
	"reload": "Reloaded", "enable": "Enabled", "disable": "Disabled",
}

// mayRun reports whether role may run the declared action.
func mayRun(decl manifest.ActionDecl, role manifest.Role) bool {
	if manifest.RoleRank(role) < manifest.RoleRank(decl.MinRole) {
		return false
	}
	return decl.Permission == "" || !manifest.InfoOf(decl.Permission).Ticketed() || role == manifest.RoleAdmin
}

// buildTableView gives each row the actions the viewer may run, each bound to the row's target and not to the slot's container.
func buildTableView(st plugin.Status, t *protocol.TableWidget, c widgetCtx) *tableView {
	tv := &tableView{Typed: len(t.Cols) > 0, Cards: t.Layout != "scroll"}
	if tv.Typed {
		fillTypedTable(tv, st, t, c)
	} else {
		for _, l := range t.Columns {
			tv.Columns = append(tv.Columns, colView{Label: l})
		}
		for _, cells := range t.Rows {
			var row tableRowView
			for j, cell := range cells {
				td := tdView{Text: cell}
				if j < len(t.Columns) {
					td.Label, td.Labeled = t.Columns[j], tv.Cards
				}
				row.Cells = append(row.Cells, td)
			}
			tv.Rows = append(tv.Rows, row)
		}
	}
	rc := c
	rc.Container = ""
	for i := range tv.Rows {
		if i < len(t.RowActions) && i < len(t.RowTargets) {
			for _, id := range t.RowActions[i] {
				if decl, ok := st.Manifest.ActionDecl(id); ok && mayRun(decl, c.Role) {
					tv.Rows[i].Actions = append(tv.Rows[i].Actions, newActionView(st, id, map[string]string{"target": t.RowTargets[i]}, rc))
					tv.Actions = true
				}
			}
		}
	}
	return tv
}

func fillTypedTable(tv *tableView, st plugin.Status, t *protocol.TableWidget, c widgetCtx) {
	title := 0
	for i, col := range t.Cols {
		if col.Priority == "title" {
			title = i
		}
	}
	for _, col := range t.Cols {
		tv.Columns = append(tv.Columns, colView{Label: col.Label, Class: colClass(col, false, false)})
	}
	for _, cells := range t.Cells {
		var row tableRowView
		for j, cell := range cells {
			col := t.Cols[j]
			isTitle := tv.Cards && j == title
			td := tdView{Cell: newCellView(cell, st, c.NodePrefix), Label: col.Label, Class: colClass(col, true, isTitle), Labeled: tv.Cards && !isTitle}
			row.Cells = append(row.Cells, td)
			if tv.Cards && col.Priority == "low" && !isTitle {
				row.More = append(row.More, td)
			}
		}
		tv.Rows = append(tv.Rows, row)
	}
}

func colClass(col protocol.Column, cell, title bool) string {
	var cls []string
	if title {
		cls = append(cls, "card-title")
	}
	switch col.Align {
	case "end":
		cls = append(cls, "num")
	case "center":
		cls = append(cls, "pw-center")
	}
	if col.Width != "" && col.Width != "auto" {
		cls = append(cls, "pw-w-"+col.Width)
	}
	if cell {
		if col.Mono {
			cls = append(cls, "mono")
		}
		if col.Wrap {
			cls = append(cls, "pw-wrap")
		}
		if col.Priority == "low" && !title {
			cls = append(cls, "pw-low")
		}
	}
	return strings.Join(cls, " ")
}

// newCellView maps a validated cell to its view; a cell with no text and no meter renders as empty.
func newCellView(cell protocol.Cell, st plugin.Status, nodePrefix string) cellView {
	cell = clampMeter(cell)
	if cell.Empty || cell.Text == "" && cell.Meter == nil {
		return cellView{Empty: true}
	}
	v := cellView{Text: cell.Text, Tone: cell.Tone, Badge: cell.Badge}
	if cell.Meter != nil {
		v.Meter, v.Pct = true, fmt.Sprintf("%.0f", *cell.Meter*100)
	}
	if cell.Href != "" {
		if ref, err := resolveRef(cell.Href, st, nodePrefix); err == nil {
			v.Href, v.Host, v.External = ref.Href, ref.Host, ref.External
		}
	}
	return v
}

// leadingDigit reports whether s starts with an ASCII digit: only then does a stat value take a tone and the numeral size.
func leadingDigit(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }

func statTone(s *protocol.StatWidget) string {
	if leadingDigit(s.Value) {
		return s.Tone
	}
	return ""
}

func buildWidgetView(st plugin.Status, w protocol.Widget, c widgetCtx, idx int) widgetView {
	v := widgetView{Kind: string(w.Kind), Title: c.shownTitle(w.Title)}
	switch w.Kind {
	case protocol.WidgetTimeseries:
		t := w.Timeseries
		metrics := make([]string, len(t.Series))
		labels := make([]string, len(t.Series))
		for i, s := range t.Series {
			metrics[i] = s.Metric
			labels[i] = s.Label
			if labels[i] == "" {
				labels[i] = s.Metric
			}
		}
		v.ChartID = fmt.Sprintf("%s-%d", c.IDPrefix, idx)
		v.Metrics, v.Labels, v.Unit = strings.Join(metrics, ","), strings.Join(labels, ","), t.Unit
		v.Range = t.Range
		if v.Range == "" {
			v.Range = "6h"
		}
	case protocol.WidgetStat:
		v.Stat, v.StatTone = w.Stat, statTone(w.Stat)
		if w.Stat.Href != "" {
			if ref, err := resolveRef(w.Stat.Href, st, c.NodePrefix); err == nil {
				v.StatLink = ref
			}
		}
	case protocol.WidgetTable:
		v.Table = buildTableView(st, w.Table, c)
	case protocol.WidgetKV:
		v.KV = w.KV.Items
	case protocol.WidgetLog:
		v.LogText = strings.Join(w.Log.Lines, "\n")
	case protocol.WidgetForm:
		f := w.Form
		fv := &formView{ActionView: newActionView(st, f.Action, nil, c), Submit: f.Submit}
		if fv.Submit == "" {
			fv.Submit = fv.Label
		}
		for _, fl := range f.Fields {
			fld := fieldView{Name: fl.Name, Label: fl.Label, Type: fl.Type, Value: fl.Value, Options: fl.Options, Required: fl.Required}
			if fl.Type == "secret" {
				fld.Value = ""
			}
			if fl.Type == "boolean" {
				fld.Checked = fl.Value == "true"
			}
			fv.Fields = append(fv.Fields, fld)
		}
		v.Form = fv
	case protocol.WidgetAction:
		av := newActionView(st, w.Action.Action, w.Action.Params, c)
		v.Action = &av
	case protocol.WidgetText:
		v.TextFormat = w.Text.Format
		if w.Text.Format == "lite" {
			v.TextHTML = sanitizeText(w.Text.Text)
		} else {
			v.TextPlain = w.Text.Text
		}
	case protocol.WidgetLink:
		v.LinkText = w.Link.Text
		for _, l := range w.Link.Links {
			if ref, err := resolveRef(l.URL, st, c.NodePrefix); err == nil {
				v.Links = append(v.Links, linkView{Label: l.Label, Href: ref.Href, Host: ref.Host, External: ref.External})
			}
		}
	case protocol.WidgetStatus:
		for _, it := range w.Status.Items {
			led := ""
			switch it.State {
			case "up":
				led = "ok"
			case "down":
				led = "crit"
			}
			v.Items = append(v.Items, statusItemView{Name: it.Name, Detail: it.Detail, Led: led})
		}
	}
	return v
}
