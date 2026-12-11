package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// confirmView is the host-written body of the confirmation dialog.
type confirmView struct {
	ActionView
	Button, Back, Refusal string
}

// resultView is the host-written outcome of an action, shown in the same dialog.
type resultView struct {
	ActionView
	OK, Ran, Page       bool
	Outcome, Note, Says string
	Back                string
	Widgets             template.HTML
	Retry               *confirmView
}

// actionCall is one action request after the host has resolved it against the running manifest.
type actionCall struct {
	st              plugin.Status
	decl            manifest.ActionDecl
	info            manifest.PermInfo
	ticketed        bool
	gone            bool
	role            manifest.Role
	node, container string
	params          map[string]string
	back            string
}

var refusedText sync.Map

// pluginText returns s, or fallback when s carries a bidi or C1 control character; each refusal is logged once.
func pluginText(pluginID, key, field, s, fallback string) string {
	if !plugin.HasBidiOrC1(s) {
		return s
	}
	if _, seen := refusedText.LoadOrStore(pluginID+"\x00"+key+"\x00"+field, true); !seen {
		webLog.Warnf("web: plugin %s %s: %s has a bidi or C1 control character; showing %q instead", pluginID, key, field, fallback)
	}
	return fallback
}

func confirmHref(av ActionView) string {
	q := url.Values{"plugin": {av.PluginID}, "action": {av.ID}}
	if av.Node != "" {
		q.Set("node", av.Node)
	}
	if av.Container != "" {
		q.Set("container", av.Container)
	}
	for _, p := range av.Params {
		if p.K == "target" {
			q.Set("target", p.V)
		} else {
			q.Set("param."+p.K, p.V)
		}
	}
	return "/plugins/confirm?" + q.Encode()
}

// actionButton is the compact button that opens the host confirmation dialog for av.
func actionButton(av ActionView) template.HTML {
	return execWidgetTemplate("pw-button", av)
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// actionParams reads param.* and, for the dialog's own URL only, target.
func actionParams(vals url.Values, withTarget bool) map[string]string {
	params := map[string]string{}
	if v := vals.Get("param.target"); v != "" && len(v) <= protocol.MaxWidgetString {
		params["target"] = v
	}
	for k, v := range vals {
		if name, ok := strings.CutPrefix(k, "param."); ok && len(v) > 0 && len(params) < 64 && len(v[0]) <= protocol.MaxWidgetString {
			params[name] = v[0]
		}
	}
	if v := vals.Get("target"); withTarget && v != "" && len(v) <= protocol.MaxWidgetString {
		params["target"] = v
	}
	return params
}

// localPath returns p when it is a path on this site, else "".
func localPath(p string) string {
	u, err := url.Parse(p)
	if err != nil || p == "" || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n") {
		return ""
	}
	return p
}

// resolveAction checks the request against the running manifest and the viewer's role; it answers the request itself when it returns false.
func resolveAction(w http.ResponseWriter, r *http.Request, d Deps, vals url.Values, withTarget bool) (*actionCall, bool) {
	m := pluginManager(d)
	if m == nil {
		renderNotFound(w, r, d, "plugins are unavailable")
		return nil, false
	}
	pid, aid := vals.Get("plugin"), vals.Get("action")
	c := &actionCall{role: manifest.Role(currentRole(r)), node: vals.Get("node"), container: vals.Get("container"), params: actionParams(vals, withTarget)}
	c.back = localPath(vals.Get("back"))
	if c.back == "" {
		c.back = actionBackPath(r)
	}
	st, err := m.Get(pid)
	switch {
	case errors.Is(err, protocol.ErrNotFound) && manifest.IDPattern.MatchString(pid):
		c.st.ID, c.decl, c.gone = pid, manifest.ActionDecl{ID: aid, Label: aid}, true
		return c, true
	case err != nil:
		renderPluginErr(w, r, d, err)
		return nil, false
	}
	decl, ok := st.Manifest.ActionDecl(aid)
	if !ok {
		renderNotFound(w, r, d, "no such action")
		return nil, false
	}
	c.st, c.decl, c.info = st, decl, manifest.InfoOf(decl.Permission)
	c.ticketed = decl.Permission != "" && c.info.Ticketed()
	if !mayRun(decl, c.role) {
		needs := decl.MinRole
		if c.ticketed {
			needs = manifest.RoleAdmin
		}
		if !isHTMX(r) {
			renderDenied(w, r, d)
			return nil, false
		}
		writeDialog(w, http.StatusForbidden, "pc-denied", confirmView{ActionView: ActionView{Needs: needs}, Back: c.back})
		return nil, false
	}
	if c.ticketed && (c.container != "" && !protocol.ValidRowKey(c.container) || c.params["target"] != "" && !protocol.ValidRowKey(c.params["target"])) {
		http.Error(w, "invalid target", http.StatusBadRequest)
		return nil, false
	}
	return c, true
}

func writeDialog(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(execWidgetTemplate(name, data)))
}

func (c *actionCall) view(r *http.Request, d Deps) ActionView {
	csrf := ""
	if sess, ok := sessionFromContext(r); ok {
		csrf = sess.CSRF
	}
	av := newActionView(c.st, c.decl.ID, c.params, widgetCtx{CSRF: csrf, Node: c.node, Container: c.container, Role: c.role, NodeName: nodeDisplayName(r, d, c.node)})
	if c.gone {
		av.PluginName, av.Label = c.st.ID, c.decl.ID
	}
	return av
}

// button names the act: the label and, for a ticketed action on a named target, the target.
func (v confirmView) button() string {
	if v.Ticketed && v.Target != "host" {
		return v.Label + " " + v.Target
	}
	return v.Label
}

// grantRefusal is the host's reason it will not run c now, or "" when the daemon should be asked.
func (c *actionCall) grantRefusal() string {
	st := c.st
	name := pluginText(st.ID, c.decl.ID, "name", st.Manifest.Name, st.ID)
	if c.gone {
		return st.ID + " is no longer installed"
	}
	if c.node == "" {
		switch {
		case st.State != plugin.StateEnabled:
			return name + " is disabled"
		case !st.Running:
			return name + " is not running"
		}
	}
	if !c.ticketed || c.node != "" {
		return ""
	}
	perm := c.decl.Permission
	if !slices.Contains(st.Granted, perm) {
		return fmt.Sprintf("%s is not granted %s", name, perm)
	}
	ps := st.GrantedScope.Perms[perm]
	if len(c.info.Verbs) > 0 && !ps.AllowsVerb(c.decl.Verb) {
		return fmt.Sprintf("%s %s is outside the grant of %s", perm, c.decl.Verb, name)
	}
	if t := actionTarget(c.info, c.container, c.params); c.info.Targets != "" && !manifest.TargetMatch(ps.Targets, t, true) {
		return fmt.Sprintf("%s is not among the targets %s was granted", t, name)
	}
	return ""
}

// confirmBody builds the dialog body; it mints the nonce of a ticketed action, the only place one is minted.
func (c *actionCall) confirmBody(r *http.Request, d Deps) confirmView {
	v := confirmView{ActionView: c.view(r, d), Back: c.back}
	if v.Refusal = c.grantRefusal(); v.Refusal != "" {
		return v
	}
	v.Button = v.button()
	if sess, ok := sessionFromContext(r); ok && c.ticketed {
		v.Nonce = actionNonces.mint(nonceBind{CSRF: sess.CSRF, Plugin: c.st.ID, Action: c.decl.ID, Perm: string(c.decl.Permission), Verb: c.decl.Verb, Node: c.node, Container: c.container, Target: c.params["target"]})
	}
	return v
}

// pluginConfirmHandler serves the dialog body: GET for buttons, POST (CSRF-checked) for form widgets.
func pluginConfirmHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vals := r.URL.Query()
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid form", http.StatusBadRequest)
				return
			}
			vals = r.PostForm
		}
		c, ok := resolveAction(w, r, d, vals, r.Method == http.MethodGet)
		if !ok {
			return
		}
		if !c.gone && !c.decl.Mutating && !c.ticketed {
			runAction(w, r, d, c)
			return
		}
		body := execWidgetTemplate("pc-body", c.confirmBody(r, d))
		if isHTMX(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
			return
		}
		renderActionPage(w, r, d, c, body, http.StatusOK)
	}
}

type PluginActionPageData struct {
	PageData
	Body template.HTML
}

func renderActionPage(w http.ResponseWriter, r *http.Request, d Deps, c *actionCall, body template.HTML, status int) {
	name := c.st.Manifest.Name
	if name == "" {
		name = c.st.ID
	}
	data := PluginActionPageData{PageData: newPageData(r, d, pluginText(c.st.ID, c.decl.ID, "label", c.decl.Label, c.decl.ID), pluginText(c.st.ID, c.decl.ID, "name", name, c.st.ID)), Body: body}
	if err := renderIntegrationsPageStatus(w, "plugin_action.html", data, status); err != nil {
		webLog.Errorf("web: render plugin action: %v", err)
	}
}

// resultBack is where the no-JavaScript result page leads: the container's drawer when the action had one.
func (c *actionCall) resultBack() string {
	if c.container == "" {
		return c.back
	}
	prefix := ""
	if c.node != "" {
		prefix = "/n/" + url.PathEscape(c.node)
	}
	return nodeHref(prefix, "/monitoring?container="+url.QueryEscape(c.container))
}

func writeResult(w http.ResponseWriter, r *http.Request, d Deps, c *actionCall, v resultView, status int) {
	if v.Back == "" {
		v.Back = c.resultBack()
	}
	if isHTMX(r) {
		writeDialog(w, status, "pc-result", v)
		return
	}
	v.Page = true
	renderActionPage(w, r, d, c, execWidgetTemplate("pc-result", v), status)
}

// pluginActionHandler runs a confirmed action and answers with the host-written outcome.
func pluginActionHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		c, ok := resolveAction(w, r, d, r.PostForm, false)
		if !ok {
			return
		}
		if c.decl.Mutating && r.PostForm.Get("confirmed") != "1" {
			http.Error(w, "this action needs confirmation", http.StatusBadRequest)
			return
		}
		runAction(w, r, d, c)
	}
}

// runAction checks the nonce and the grant, invokes the action, audits it and writes the result.
func runAction(w http.ResponseWriter, r *http.Request, d Deps, c *actionCall) {
	sess, _ := sessionFromContext(r)
	v := resultView{ActionView: c.view(r, d)}
	if c.ticketed && (sess == nil || !actionNonces.take(r.PostForm.Get("nonce"), nonceBind{CSRF: sess.CSRF, Plugin: c.st.ID, Action: c.decl.ID, Perm: string(c.decl.Permission), Verb: c.decl.Verb,
		Node: c.node, Container: c.container, Target: c.params["target"]}, sess.UserID)) {
		v.Outcome, v.Note = "already sent", "This dialog was already used or is out of date. Close it and open the action again."
		writeResult(w, r, d, c, v, http.StatusConflict)
		return
	}
	if why := c.grantRefusal(); why != "" {
		v.Outcome, v.Note = "refused", why
		c.audit(d, r, errRefusedHere, protocol.ActionResult{})
		writeResult(w, r, d, c, v, http.StatusOK)
		return
	}
	var reauth int64
	var err error
	if c.info.Tier == manifest.TierCritical && c.ticketed {
		if a := r.PostForm.Get("reauth_assertion"); a != "" {
			if err = consumeReauth(d, r, sess, r.PostForm.Get("reauth_ceremony"), a, reauthBind(r.PostForm)); err == nil {
				reauth = time.Now().Unix()
			}
		}
	}
	var res protocol.ActionResult
	if err == nil {
		ur := protocol.UIActionRequest{PluginID: c.st.ID, Node: c.node, Reauth: reauth, TypedHost: r.PostForm.Get("typed_host"), Request: protocol.ActionRequest{
			Action: c.decl.ID, Context: protocol.SlotContext{Node: c.node, Container: c.container}, User: protocol.UserContext{Name: auditUser(r), Role: c.role},
			Params: c.params, Confirmed: r.PostForm.Get("confirmed") == "1",
		}}
		if c.ticketed {
			ur.Permission, ur.Verb, ur.Target = c.decl.Permission, c.decl.Verb, actionTarget(c.info, c.container, c.params)
		}
		res, err = pluginManager(d).InvokeAction(ur)
	}
	c.audit(d, r, err, res)
	if err != nil {
		webLog.Warnf("web: plugin %s action %s: %v", c.st.ID, c.decl.ID, err)
		v.Outcome, v.Note = "refused", "The action failed. Details are in the plugin's log."
		if msg, shown := actionRefusal(err); shown {
			v.Note = msg
		} else {
			v.Ran, v.Outcome = true, "failed"
		}
		if errors.Is(err, errReauth) {
			v.Outcome = "the passkey check failed"
		}
		if errors.Is(err, protocol.ErrReauthRequired) || errors.Is(err, protocol.ErrTypedHost) || errors.Is(err, errReauth) {
			retry := c.confirmBody(r, d)
			if retry.Refusal == "" {
				v.Retry = &retry
			}
		}
		writeResult(w, r, d, c, v, http.StatusOK)
		return
	}
	v.Ran, v.OK, v.Outcome = true, res.OK, "sent"
	if !res.OK {
		v.Outcome = "sent; the plugin reported a failure"
	}
	v.Says = pluginText(c.st.ID, c.decl.ID, "message", res.Message, "")
	if len(res.Widgets) > 0 && validateRender(protocol.RenderResult{Widgets: res.Widgets}, c.st) == nil {
		csrf := ""
		if sess != nil {
			csrf = sess.CSRF
		}
		v.Widgets = renderWidgets(c.st, res.Widgets, widgetCtx{CSRF: csrf, Node: c.node, Container: c.container, Role: c.role, NodeName: nodeDisplayName(r, d, c.node),
			IDPrefix: "pa-" + c.st.ID + "-" + c.decl.ID, PluginName: c.st.Manifest.Name, NodePrefix: nodeFrom(r).Prefix})
	}
	w.Header().Set("HX-Trigger", "plugin-action-done")
	writeResult(w, r, d, c, v, http.StatusOK)
}

var errRefusedHere = errors.New("refused by the web host")

func (c *actionCall) audit(d Deps, r *http.Request, err error, res protocol.ActionResult) {
	if !c.decl.Mutating {
		return
	}
	target := ""
	if c.node != "" {
		target = "node " + c.node
	}
	if c.container != "" {
		target = strings.TrimSpace(target + " container " + c.container)
	}
	if c.ticketed {
		outcome := "sent"
		switch {
		case errors.Is(err, errReauth), errors.Is(err, protocol.ErrReauthRequired):
			outcome = "reauth-failed"
		case err != nil:
			outcome = "refused"
		case !res.OK:
			outcome = "sent; plugin reported failure"
		}
		target = strings.TrimSpace(fmt.Sprintf("%s %s %s %s [%s]", c.decl.Permission, c.decl.Verb, actionTarget(c.info, c.container, c.params), target, outcome))
	}
	logAudit(d, r, "plugin.action", c.st.ID+"/"+c.decl.ID, "", target)
}
