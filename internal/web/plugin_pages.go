package web

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type pluginSlotRef struct {
	Plugin, SlotID, Title, Src string
	// Wrap is Src asking for the whole wrapper, swapped in with outerHTML.
	Wrap string
}

// pluginNodeID is the fleet node a request is scoped to, or "" for this host.
func pluginNodeID(r *http.Request) string {
	if ns := nodeFrom(r); !ns.Self {
		return ns.ID
	}
	return ""
}

// slotOffers lists the slot offers of one kind the signed-in user's role may see; it never calls a plugin.
func slotOffers(r *http.Request, d Deps, slot manifest.Slot) []plugin.SlotOffer {
	m := pluginManager(d)
	if m == nil {
		return nil
	}
	offers, err := m.Slots(pluginNodeID(r), slot)
	if err != nil {
		webLog.Warnf("web: plugin slots %s: %v", slot, err)
		return nil
	}
	rank := manifest.RoleRank(manifest.Role(currentRole(r)))
	var out []plugin.SlotOffer
	for _, o := range offers {
		if rank >= manifest.RoleRank(o.MinRole) && rank > 0 {
			out = append(out, o)
		}
	}
	return out
}

func slotRefFor(r *http.Request, o plugin.SlotOffer, container string) pluginSlotRef {
	q := url.Values{"slot": {string(o.Slot)}, "plugin": {o.PluginID}, "slot_id": {o.SlotID}}
	if container != "" {
		q.Set("container", container)
	}
	src := nodeHref(nodeFrom(r).Prefix, "/plugins/slot?"+q.Encode())
	return pluginSlotRef{Plugin: o.PluginName, SlotID: o.SlotID, Title: o.Title, Src: src, Wrap: src + "&wrap=1"}
}

func slotRefs(r *http.Request, d Deps, slot manifest.Slot) []pluginSlotRef {
	var out []pluginSlotRef
	for _, o := range slotOffers(r, d, slot) {
		out = append(out, slotRefFor(r, o, ""))
	}
	return out
}

func pluginNavFor(r *http.Request, d Deps) []NavItem {
	var out []NavItem
	prefix := nodeFrom(r).Prefix
	for _, o := range slotOffers(r, d, manifest.SlotNavPage) {
		out = append(out, NavItem{Href: nodeHref(prefix, "/p/"+url.PathEscape(o.PluginID)+"/"+url.PathEscape(o.SlotID)), Icon: "plug", Label: o.Title})
	}
	return out
}

type PluginPageData struct {
	PageData
	Slot pluginSlotRef
}

func pluginPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pid, sid := r.PathValue("plugin"), r.PathValue("page")
		for _, o := range slotOffers(r, d, manifest.SlotNavPage) {
			if o.PluginID != pid || o.SlotID != sid {
				continue
			}
			data := PluginPageData{PageData: newPageData(r, d, o.Title, o.PluginName), Slot: slotRefFor(r, o, "")}
			if err := renderIntegrationsPageStatus(w, "plugin_page.html", data, http.StatusOK); err != nil {
				webLog.Errorf("web: render plugin page: %v", err)
			}
			return
		}
		renderNotFound(w, r, d, "no such page")
	}
}

func pluginSlotHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		slot := manifest.Slot(q.Get("slot"))
		known := false
		for _, s := range manifest.V1Slots {
			known = known || s == slot
		}
		if !known || slot.HostRendered() {
			http.Error(w, "unknown slot", http.StatusBadRequest)
			return
		}
		container := q.Get("container")
		offers := slotOffers(r, d, slot)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		pid, sid := q.Get("plugin"), q.Get("slot_id")
		if pid == "" {
			for _, o := range offers {
				fmt.Fprintf(w, `<div class="plugin-slot-host" hx-get="%s" hx-trigger="load" hx-swap="outerHTML"><div class="note">Loading %s&hellip;</div></div>`,
					html.EscapeString(slotRefFor(r, o, container).Wrap), html.EscapeString(o.PluginName))
			}
			return
		}
		for _, o := range offers {
			if o.PluginID != pid || o.SlotID != sid {
				continue
			}
			req := plugin.UIRequest{PluginID: pid, Node: pluginNodeID(r), Request: protocol.SlotRequest{
				Slot: slot, SlotID: sid, Context: protocol.SlotContext{Node: pluginNodeID(r), Container: container},
			}}
			body, empty, state := renderSlot(r.Context(), d, r, req)
			switch {
			case slot == manifest.SlotNavPage:
				if empty {
					body = emptyPage(r, o, state)
				}
			case q.Get("wrap") == "1":
				if empty {
					return
				}
				body = wrapSlot(o, body)
			}
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}
}

type slotWrapView struct {
	Panel         bool
	Title, Plugin string
	Body          template.HTML
}

// wrapSlot puts the host-written panel head or section label around a rendered slot.
func wrapSlot(o plugin.SlotOffer, body template.HTML) template.HTML {
	v := slotWrapView{Panel: o.Slot == manifest.SlotDashboardPanel, Plugin: o.PluginName, Body: body}
	switch o.Slot {
	case manifest.SlotDashboardPanel, manifest.SlotHostSection, manifest.SlotContainerSection, manifest.SlotAlertSection:
		v.Title = o.Title
	}
	return execWidgetTemplate("pw-wrap", v)
}

type emptyPageView struct {
	Unconfigured   bool
	Name, Settings string
}

// emptyPage is the host-written state of a nav.page that rendered no widgets.
func emptyPage(r *http.Request, o plugin.SlotOffer, state string) template.HTML {
	v := emptyPageView{Unconfigured: state == "unconfigured", Name: o.PluginName}
	if v.Unconfigured && currentRole(r) == string(RoleAdmin) {
		v.Settings = "/integrations/" + url.PathEscape(o.PluginID)
	}
	return execWidgetTemplate("pw-empty", v)
}

type PluginActionPageData struct {
	PageData
	Back    string
	Label   string
	OK      bool
	Message string
	Widgets template.HTML
}

// actionBackPath is the local path the action was submitted from, or "/" when the Referer is missing or not this site.
func actionBackPath(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || u.Host != r.Host || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || u.Path == "/plugins/action" {
		return "/"
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery
	}
	return u.Path
}

func pluginActionHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		pid, aid := r.PostForm.Get("plugin"), r.PostForm.Get("action")
		st, err := m.Get(pid)
		if err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		decl, ok := st.Manifest.ActionDecl(aid)
		if !ok {
			renderNotFound(w, r, d, "no such action")
			return
		}
		role := manifest.Role(currentRole(r))
		info := manifest.InfoOf(decl.Permission)
		ticketed := decl.Permission != "" && info.Ticketed()
		if manifest.RoleRank(role) < manifest.RoleRank(decl.MinRole) || ticketed && role != manifest.RoleAdmin {
			renderDenied(w, r, d)
			return
		}
		confirmed := r.PostForm.Get("confirmed") == "1"
		if decl.Mutating && !confirmed {
			http.Error(w, "this action needs confirmation", http.StatusBadRequest)
			return
		}
		sess, _ := sessionFromContext(r)
		if ticketed && (sess == nil || !actionNonces.take(r.PostForm.Get("nonce"), nonceBind{CSRF: sess.CSRF, Plugin: pid, Action: aid, Perm: string(decl.Permission), Verb: decl.Verb,
			Node: r.PostForm.Get("node"), Container: r.PostForm.Get("container"), Target: r.PostForm.Get("param.target")}, sess.UserID)) {
			http.Error(w, "this page is out of date or the action was already sent; reload it and try again", http.StatusConflict)
			return
		}
		params := map[string]string{}
		if v := r.PostForm.Get("param.target"); v != "" && len(v) <= protocol.MaxWidgetString {
			params["target"] = v
		}
		for k, v := range r.PostForm {
			if name, ok := strings.CutPrefix(k, "param."); ok && len(v) > 0 && len(params) < 64 && len(v[0]) <= protocol.MaxWidgetString {
				params[name] = v[0]
			}
		}
		node, container := r.PostForm.Get("node"), r.PostForm.Get("container")
		data := PluginActionPageData{PageData: newPageData(r, d, decl.Label, st.Manifest.Name), Label: decl.Label, Back: actionBackPath(r)}
		var reauth int64
		var err2 error
		if info.Tier == manifest.TierCritical && ticketed {
			if a := r.PostForm.Get("reauth_assertion"); a != "" {
				if err2 = consumeReauth(d, r, sess, r.PostForm.Get("reauth_ceremony"), a, reauthBind(r.PostForm)); err2 == nil {
					reauth = time.Now().Unix()
				}
			}
		}
		var res protocol.ActionResult
		if err2 == nil {
			user := protocol.UserContext{Name: auditUser(r), Role: role}
			ur := protocol.UIActionRequest{PluginID: pid, Node: node, Reauth: reauth, TypedHost: r.PostForm.Get("typed_host"), Request: protocol.ActionRequest{
				Action: aid, Context: protocol.SlotContext{Node: node, Container: container}, User: user, Params: params, Confirmed: confirmed,
			}}
			if ticketed {
				ur.Permission, ur.Verb, ur.Target = decl.Permission, decl.Verb, actionTarget(info, container, params)
			}
			res, err = m.InvokeAction(ur)
		} else {
			err = err2
		}
		if decl.Mutating {
			target := ""
			if node != "" {
				target = "node " + node
			}
			if container != "" {
				target = strings.TrimSpace(target + " container " + container)
			}
			if ticketed {
				outcome := "sent"
				switch {
				case errors.Is(err, errReauth), errors.Is(err, protocol.ErrReauthRequired):
					outcome = "reauth-failed"
				case err != nil:
					outcome = "refused"
				case !res.OK:
					outcome = "sent; plugin reported failure"
				}
				target = strings.TrimSpace(fmt.Sprintf("%s %s %s %s [%s]", decl.Permission, decl.Verb, actionTarget(info, container, params), target, outcome))
			}
			logAudit(d, r, "plugin.action", pid+"/"+aid, "", target)
		}
		if err != nil {
			webLog.Warnf("web: plugin %s action %s: %v", pid, aid, err)
			data.Message = "The action failed. Details are in the plugin's log."
			if msg, shown := actionRefusal(err); shown {
				data.Message = msg
			}
			if errors.Is(err, protocol.ErrReauthRequired) || errors.Is(err, protocol.ErrTypedHost) || errors.Is(err, errReauth) {
				data.Widgets = renderWidgets(st, []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: aid, Params: params}}},
					widgetCtx{CSRF: sess.CSRF, Node: node, Container: container, Role: role, NodeName: nodeDisplayName(r, d, node), IDPrefix: "pa-" + pid + "-" + aid, PluginName: st.Manifest.Name, NodePrefix: nodeFrom(r).Prefix})
			}
		} else {
			data.OK, data.Message = res.OK, res.Message
			if len(res.Widgets) > 0 && validateRender(protocol.RenderResult{Widgets: res.Widgets}, st) == nil {
				csrf := ""
				if sess != nil {
					csrf = sess.CSRF
				}
				data.Widgets = renderWidgets(st, res.Widgets, widgetCtx{CSRF: csrf, Node: node, Container: container, Role: role, NodeName: nodeDisplayName(r, d, node), IDPrefix: "pa-" + pid + "-" + aid, PluginName: st.Manifest.Name, NodePrefix: nodeFrom(r).Prefix})
			}
		}
		if err := renderIntegrationsPageStatus(w, "plugin_action.html", data, http.StatusOK); err != nil {
			webLog.Errorf("web: render plugin action: %v", err)
		}
	}
}

// actionRefusal returns the host's own reason for an action it refused, which the admin should see.
func actionRefusal(err error) (string, bool) {
	for _, e := range []error{protocol.ErrBusy, protocol.ErrTicket, protocol.ErrRateLimited, protocol.ErrReauthRequired, protocol.ErrTypedHost, protocol.ErrPermissionDenied, protocol.ErrNeedsRoot, protocol.ErrNotAvailable, protocol.ErrActionMismatch, errReauth} {
		if errors.Is(err, e) {
			return flashReason(err), true
		}
	}
	return "", false
}

func pluginFileHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		name := r.PathValue("name")
		if m == nil || !manifest.FileNamePattern.MatchString(name) {
			http.NotFound(w, r)
			return
		}
		decl, data, err := m.File(r.PathValue("id"), name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
		h.Set("Content-Type", decl.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	}
}
