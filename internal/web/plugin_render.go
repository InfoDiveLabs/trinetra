package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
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
	PluginID  string
	ID        string
	Label     string
	Confirm   string
	Mutating  bool
	Params    []kvPair
	Node      string
	Container string
	CSRF      string
	Ticketed  bool
	Critical  bool
	Denied    bool
	Perm      string
	Verb      string
	Target    string
	NodeName  string
	Nonce     string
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
	Refused   string
	Kind      string
	Title     string
	ChartID   string
	Metrics   string
	Labels    string
	Range     string
	Unit      string
	Stat      *protocol.StatWidget
	Table     *tableView
	KV        []protocol.KV
	LogText   string
	Form      *formView
	Action    *ActionView
	TextHTML  template.HTML
	TextPlain string
	Items     []statusItemView
	LinkText  string
	Links     []linkView
}

type linkView struct {
	Label, Href, Host string
}

type tableRowView struct {
	Cells   []string
	Actions []ActionView
}

type tableView struct {
	Columns []string
	Rows    []tableRowView
	Actions bool
}

type slotView struct {
	PluginID string
	Widgets  []widgetView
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
		widgetTmpl, widgetTmplErr = template.New("plugin_widgets.html").Funcs(funcMap).ParseFS(templatesFS, "templates/plugin_widgets.html")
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
func renderSlot(ctx context.Context, d Deps, r *http.Request, req plugin.UIRequest) template.HTML {
	name := req.PluginID
	var mgr plugin.Manager
	if d.Plugins != nil {
		mgr = d.Plugins()
	}
	if mgr == nil {
		return errorCard(name, "is not running")
	}
	st, err := mgr.Get(req.PluginID)
	if err != nil {
		webLog.Warnf("web: plugin %s slot %s: %v", req.PluginID, req.Request.SlotID, err)
		return errorCard(name, "is not running")
	}
	if st.Manifest.Name != "" {
		name = st.Manifest.Name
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
		return errorCard(name, "timed out")
	}
	if out.err != nil {
		webLog.Warnf("web: plugin %s slot %s: %v", req.PluginID, req.Request.SlotID, out.err)
		switch {
		case errors.Is(out.err, protocol.ErrDeadline) || errors.Is(out.err, context.DeadlineExceeded):
			return errorCard(name, "timed out")
		case isNotRunning(out.err):
			return errorCard(name, "is not running")
		}
		return errorCard(name, "failed")
	}
	refused, err := validateView(out.res, st)
	if err != nil {
		webLog.Warnf("web: plugin %s slot %s: invalid view: %v", req.PluginID, req.Request.SlotID, err)
		return errorCard(name, "returned an invalid view")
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
	return renderWidgets(st, out.res.Widgets, widgetCtx{
		CSRF: csrf, Node: req.Node, Container: req.Request.Context.Container, Role: manifest.Role(currentRole(r)), NodeName: hostNameFor(r, d),
		IDPrefix: "pc-" + req.PluginID + "-" + req.Request.SlotID, Refused: refused,
	})
}

type widgetCtx struct {
	CSRF, Node, Container, IDPrefix, NodeName string
	Role                                      manifest.Role
	Refused                                   map[int]string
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
	sv := slotView{PluginID: st.ID}
	for i, w := range ws {
		if why, ok := c.Refused[i]; ok {
			sv.Widgets = append(sv.Widgets, widgetView{Refused: why})
			continue
		}
		sv.Widgets = append(sv.Widgets, buildWidgetView(st, w, c, i))
	}
	return execWidgetTemplate("pw-slot", sv)
}

func newActionView(st plugin.Status, id string, params map[string]string, c widgetCtx) ActionView {
	decl, _ := st.Manifest.ActionDecl(id)
	av := ActionView{PluginID: st.ID, ID: id, Label: decl.Label, Confirm: decl.Confirm, Mutating: decl.Mutating, Node: c.Node, Container: c.Container, CSRF: c.CSRF}
	if av.Label == "" {
		av.Label = id
	}
	if info := manifest.InfoOf(decl.Permission); decl.Permission != "" && info.Ticketed() {
		av.Ticketed, av.Critical = true, info.Tier == manifest.TierCritical
		av.Perm, av.Verb, av.NodeName = string(decl.Permission), decl.Verb, c.NodeName
		av.Target = actionTarget(info, c.Container, params)
		if c.Role != manifest.RoleAdmin {
			av.Denied = true
		} else {
			av.Nonce = actionNonces.mint(nonceBind{CSRF: c.CSRF, Plugin: st.ID, Action: id, Perm: av.Perm, Verb: av.Verb, Node: c.Node, Container: c.Container, Target: params["target"]})
		}
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		av.Params = append(av.Params, kvPair{k, params[k]})
	}
	return av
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
	tv := &tableView{Columns: t.Columns}
	rc := c
	rc.Container = ""
	for i, cells := range t.Rows {
		row := tableRowView{Cells: cells}
		if i < len(t.RowActions) && i < len(t.RowTargets) {
			for _, id := range t.RowActions[i] {
				if decl, ok := st.Manifest.ActionDecl(id); ok && mayRun(decl, c.Role) {
					row.Actions = append(row.Actions, newActionView(st, id, map[string]string{"target": t.RowTargets[i]}, rc))
					tv.Actions = true
				}
			}
		}
		tv.Rows = append(tv.Rows, row)
	}
	return tv
}

func buildWidgetView(st plugin.Status, w protocol.Widget, c widgetCtx, idx int) widgetView {
	v := widgetView{Kind: string(w.Kind), Title: w.Title}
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
		v.Stat = w.Stat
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
		if w.Text.Format == "lite" {
			v.TextHTML = sanitizeText(w.Text.Text)
		} else {
			v.TextPlain = w.Text.Text
		}
	case protocol.WidgetLink:
		v.LinkText = w.Link.Text
		for _, l := range w.Link.Links {
			if host, err := linkURLHost(l.URL); err == nil {
				v.Links = append(v.Links, linkView{Label: l.Label, Href: l.URL, Host: host})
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
