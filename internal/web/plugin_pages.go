package web

import (
	"cmp"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type pluginSlotRef struct {
	Plugin, SlotID, Title, Src string
	// Labelled is set when the loaded slot carries a host label the placeholder must already show.
	Labelled bool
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
			o.Title = pluginText(o.PluginID, o.SlotID, "slot title", o.Title, o.SlotID)
			o.PluginName = pluginText(o.PluginID, o.SlotID, "name", o.PluginName, o.PluginID)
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
	if o.Slot == manifest.SlotNavPage {
		if k, v, ok := pageParam(r.URL.RawQuery); ok {
			q.Set("pk", k)
			q.Set("pv", v)
		}
	}
	src := nodeHref(nodeFrom(r).Prefix, "/plugins/slot?"+q.Encode())
	labelled := o.Slot == manifest.SlotContainerSection || o.Slot == manifest.SlotAlertSection
	return pluginSlotRef{Plugin: o.PluginName, SlotID: o.SlotID, Title: o.Title, Src: src, Wrap: src + "&wrap=1", Labelled: labelled}
}

// pageParam returns the one query parameter of a nav page request when it is a valid page parameter; any other query is ignored.
func pageParam(raw string) (key, val string, ok bool) {
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 1 || strings.Contains(raw, "&") {
		return "", "", false
	}
	for k, v := range q {
		if len(v) == 1 && protocol.ValidPageParam(k, v[0]) {
			return k, v[0], true
		}
	}
	return "", "", false
}

// slotPageParam reads the parameter the page handler put on its nav page slot URL.
func slotPageParam(q url.Values) map[string]string {
	k, v := q.Get("pk"), q.Get("pv")
	if len(q["pk"]) != 1 || len(q["pv"]) != 1 || !protocol.ValidPageParam(k, v) {
		return nil
	}
	return map[string]string{k: v}
}

func slotRefs(r *http.Request, d Deps, slot manifest.Slot) []pluginSlotRef {
	var out []pluginSlotRef
	for _, o := range slotOffers(r, d, slot) {
		out = append(out, slotRefFor(r, o, ""))
	}
	return out
}

// navHeadings maps a nav.page section to the core sidebar heading it sits under.
var navHeadings = map[string]string{"monitor": "Monitor", "settings": "Settings"}

// maxNavPerHeading is how many plugin pages sit under one core heading; the rest stay under "Plugins".
const maxNavPerHeading = 8

func navItemFor(o plugin.SlotOffer, prefix string) NavItem {
	ic := o.Icon
	if _, ok := navIcons[ic]; !ok {
		ic = "plug"
	}
	return NavItem{Href: nodeHref(prefix, "/p/"+url.PathEscape(o.PluginID)+"/"+url.PathEscape(o.SlotID)), Icon: ic, Label: o.Title}
}

// pluginNavFor puts the plugin pages the role may see under the core headings of nav, after each heading's core entries; the rest form a "Plugins" group directly under Monitor (at the end when there is no Monitor heading). Placement consent is the daemon's: an offer is only here when its placement was granted.
func pluginNavFor(r *http.Request, d Deps, nav []NavItem) []NavItem {
	var rest []NavItem
	offers := slotOffers(r, d, manifest.SlotNavPage)
	slices.SortStableFunc(offers, func(a, b plugin.SlotOffer) int {
		if c := cmp.Compare(manifest.SlotDecl{Order: a.Order}.SortOrder(), manifest.SlotDecl{Order: b.Order}.SortOrder()); c != 0 {
			return c
		}
		if c := cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return cmp.Or(cmp.Compare(a.PluginID, b.PluginID), cmp.Compare(a.SlotID, b.SlotID))
	})
	shown := map[string]bool{}
	for _, it := range nav {
		if it.Heading != "" {
			shown[it.Heading] = true
		}
	}
	prefix := nodeFrom(r).Prefix
	placed := map[string][]NavItem{}
	for _, o := range offers {
		it := navItemFor(o, prefix)
		if h := navHeadings[o.Section]; shown[h] && len(placed[h]) < maxNavPerHeading {
			placed[h] = append(placed[h], it)
			continue
		}
		rest = append(rest, it)
	}
	merged := make([]NavItem, 0, len(nav)+len(offers)+1)
	cur := ""
	more := func() {
		if cur == "Monitor" && len(rest) > 0 {
			merged = append(merged, NavItem{Heading: "Plugins"})
			merged = append(merged, rest...)
			rest = nil
		}
	}
	for _, it := range nav {
		if it.Heading != "" {
			merged = append(merged, placed[cur]...)
			more()
			cur = it.Heading
		}
		merged = append(merged, it)
	}
	merged = append(merged, placed[cur]...)
	more()
	if len(rest) > 0 {
		merged = append(merged, NavItem{Heading: "Plugins"})
		merged = append(merged, rest...)
	}
	return merged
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
			data := PluginPageData{PageData: newPageData(r, d, o.Title, pluginPageSub(d, o)), Slot: slotRefFor(r, o, "")}
			if err := renderIntegrationsPageStatus(w, "plugin_page.html", data, http.StatusOK); err != nil {
				webLog.Errorf("web: render plugin page: %v", err)
			}
			return
		}
		if m := pluginManager(d); m != nil {
			if st, err := m.Get(pid); err == nil && st.State == plugin.StateInstalled && hasNavSlot(r, st, sid) {
				renderPluginOff(w, r, d, st)
				return
			}
		}
		renderNotFound(w, r, d, "no such page")
	}
}

// pluginPageSub is the page subtitle: the plugin's name, or its description when the page is named after the plugin.
func pluginPageSub(d Deps, o plugin.SlotOffer) string {
	if !strings.EqualFold(o.Title, o.PluginName) {
		return o.PluginName
	}
	if m := pluginManager(d); m != nil {
		if st, err := m.Get(o.PluginID); err == nil && st.Manifest.Description != "" {
			return hostLabel(st.Manifest.Description, 120)
		}
	}
	return "From the " + o.PluginName + " plugin"
}

func hasNavSlot(r *http.Request, st plugin.Status, slotID string) bool {
	rank := manifest.RoleRank(manifest.Role(currentRole(r)))
	for _, s := range st.Manifest.Contributes.Slots {
		if s.Slot == manifest.SlotNavPage && s.ID == slotID && rank > 0 && rank >= manifest.RoleRank(s.MinRole) {
			return true
		}
	}
	return false
}

// PluginOffData is the page a bookmark to a disabled plugin's page lands on.
type PluginOffData struct {
	PageData
	PluginName, Href string
	CanToggle        bool
}

func renderPluginOff(w http.ResponseWriter, r *http.Request, d Deps, st plugin.Status) {
	name := hostLabel(st.Manifest.Name, 60)
	if name == "" {
		name = hostLabel(st.ID, 60)
	}
	data := PluginOffData{PageData: newPageData(r, d, name, name+" is turned off"), PluginName: name, Href: "/integrations/" + url.PathEscape(st.ID), CanToggle: currentRole(r) == string(RoleAdmin)}
	tmpl, err := template.New("base.html").Funcs(funcMap).ParseFS(templatesFS, "templates/base.html", "templates/plugin_off.html")
	if err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		err = tmpl.ExecuteTemplate(w, "base.html", data)
	}
	if err != nil {
		webLog.Errorf("web: render plugin off: %v", err)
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
		alert := q.Get("alert")
		if slot == manifest.SlotAlertSection && !protocol.ValidPageParam("alert", alert) {
			http.Error(w, "bad alert", http.StatusBadRequest)
			return
		}
		offers := slotOffers(r, d, slot)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		pid, sid := q.Get("plugin"), q.Get("slot_id")
		if pid == "" && slot == manifest.SlotContainerAction {
			_, _ = w.Write([]byte(drawerActions(r, d, offers, container, q.Get("state"))))
			return
		}
		if pid == "" {
			for _, o := range offers {
				if slot == manifest.SlotAlertSection {
					_, _ = w.Write([]byte(placeholderFor(alertSlotRef(r, o, alert), o.PluginName)))
				} else {
					_, _ = w.Write([]byte(slotPlaceholder(r, o, container)))
				}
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
			switch slot {
			case manifest.SlotNavPage:
				req.Request.Context.Params = slotPageParam(q)
			case manifest.SlotAlertSection:
				req.Request.Context.Params = map[string]string{"alert": alert}
			}
			if err := protocol.CheckSlotParams(slot, req.Request.Context.Params); err != nil && slot != manifest.SlotNavPage {
				http.Error(w, "bad slot params", http.StatusBadRequest)
				return
			}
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

func slotPlaceholder(r *http.Request, o plugin.SlotOffer, container string) string {
	return placeholderFor(slotRefFor(r, o, container), o.PluginName)
}

func placeholderFor(ref pluginSlotRef, name string) string {
	label := ""
	if ref.Labelled && ref.Title != "" {
		label = `<div class="section-label"><span class="eyebrow">` + html.EscapeString(ref.Title) + `</span></div>`
	}
	return fmt.Sprintf(`<div class="plugin-slot-host" hx-get="%s" hx-trigger="load" hx-swap="outerHTML" data-plugin-name="%s">%s<div class="note">Loading %s&hellip;</div></div>`,
		html.EscapeString(ref.Wrap), html.EscapeString(name), label, html.EscapeString(name))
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

// actionRefusal returns the host's own reason for an action it refused, which the admin should see.
func actionRefusal(err error) (string, bool) {
	for _, e := range []error{protocol.ErrBusy, protocol.ErrTicket, protocol.ErrRateLimited, protocol.ErrReauthRequired, protocol.ErrTypedHost, protocol.ErrPermissionDenied, protocol.ErrNeedsRoot, protocol.ErrNotAvailable, protocol.ErrActionMismatch, protocol.ErrNotRunning, protocol.ErrUnavailable, protocol.ErrNotFound, errReauth} {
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
