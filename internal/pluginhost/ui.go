package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// UI renders plugin slots and runs plugin actions after checking the manifest's declarations.
type UI struct {
	inventory func() plugin.Inventory
	caller    uiCaller
	rows      *rowCache
	reg       *Registrar
	actions   *Actions
	node      func() string
	refuses   func(perm manifest.Permission, target string) bool
	labelled  func() map[string]bool
	why       func(perm manifest.Permission, target string) (reason string, neverStarted bool, err error)
}

var _ plugin.UI = (*UI)(nil)

// uiCaller is the plugin calls the UI makes.
type uiCaller interface {
	RenderSlot(ctx context.Context, id string, req protocol.SlotRequest) (protocol.RenderResult, error)
	RenderRows(ctx context.Context, id string, req protocol.RowsRequest) (protocol.RowsResult, error)
	InvokeAction(ctx context.Context, id string, req protocol.ActionRequest) (protocol.ActionResult, error)
}

// NewUI returns a UI over the inventory, caller and registrar.
func NewUI(inv func() plugin.Inventory, c *Caller, r *Registrar, a *Actions, node func() string) *UI {
	u := &UI{inventory: inv, reg: r, actions: a, node: node, rows: newRowCache()}
	if c != nil {
		u.caller = c
	}
	return u
}

// InvalidateRows forgets the cached columns and tiles of plugin id.
func (u *UI) InvalidateRows(id string) {
	if u != nil && u.rows != nil {
		u.rows.invalidate(id)
	}
}

func (u *UI) enabled(id string) (plugin.Installed, error) {
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return plugin.Installed{}, protocol.ErrUnavailable
	}
	p, ok := inv.Get(id)
	if !ok || p.State != plugin.StateEnabled {
		return plugin.Installed{}, fmt.Errorf("%w: %s is not enabled", protocol.ErrPermissionDenied, id)
	}
	return p, nil
}

// slotConsented reports whether a core-screen slot may be offered and rendered. An alert section always needs alerts.read. Below host_api 1.5 the slots new in 1.5 are refused; every other placement must have been consented to, an install from before consent was tracked there counting as consented to its own installed sections.
func slotConsented(p plugin.Installed, d manifest.SlotDecl) bool {
	if d.Slot == manifest.SlotAlertSection && len(manifest.Missing(p.Granted, []manifest.Permission{manifest.PermAlertsRead})) > 0 {
		return false
	}
	if !hostFloor15(p) && d.Slot.NeedsHostAPI15(d.Section) {
		return false
	}
	lines := manifest.EffectivePlacements(manifest.Manifest{HostAPI: p.Manifest.HostAPI, Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{d}}})
	return len(lines) == 0 || p.PlacementGranted(lines[0])
}

func roleOK(have, need manifest.Role) bool {
	if need == "" {
		need = manifest.RoleViewer
	}
	return manifest.RoleRank(have) >= manifest.RoleRank(need)
}

// Slots lists the enabled plugins' declarations for slot.
func (u *UI) Slots(slot manifest.Slot) ([]plugin.SlotOffer, error) {
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return nil, protocol.ErrUnavailable
	}
	var out []plugin.SlotOffer
	for _, p := range inv.Enabled() {
		for _, d := range p.Manifest.Contributes.Slots {
			if d.Slot != slot {
				continue
			}
			if !slotConsented(p, d) {
				continue
			}
			min := d.MinRole
			if min == "" {
				min = manifest.RoleViewer
			}
			out = append(out, plugin.SlotOffer{PluginID: p.ID, PluginName: p.Manifest.Name, Slot: d.Slot, SlotID: d.ID, Title: d.Title, MinRole: min,
				Order: d.Order, Section: d.Section, Icon: d.Icon})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return offerLess(out[i], out[j])
	})
	return out, nil
}

func offerLess(a, b plugin.SlotOffer) bool { return plugin.OfferLess(a, b) }

// RenderSlot asks the plugin to render a slot it declared, for a user whose role suffices.
func (u *UI) RenderSlot(r plugin.UIRequest) (protocol.RenderResult, error) {
	if r.Request.Slot.HostRendered() {
		return protocol.RenderResult{}, fmt.Errorf("slot %s is rendered by the host, not by the plugin", r.Request.Slot)
	}
	p, err := u.enabled(r.PluginID)
	if err != nil {
		return protocol.RenderResult{}, err
	}
	for _, d := range p.Manifest.Contributes.Slots {
		if d.Slot == r.Request.Slot && d.ID == r.Request.SlotID {
			if !slotConsented(p, d) {
				return protocol.RenderResult{}, fmt.Errorf("%w: %s was not granted the placement of slot %s/%s", protocol.ErrPermissionDenied, r.PluginID, d.Slot, d.ID)
			}
			if !roleOK(r.Request.User.Role, d.MinRole) {
				return protocol.RenderResult{}, fmt.Errorf("%w: slot %s needs role %s", protocol.ErrPermissionDenied, d.ID, d.MinRole)
			}
			res, err := u.caller.RenderSlot(context.Background(), r.PluginID, r.Request)
			res.Widgets = u.hideProtected(p, r.Request.Context.Container, res.Widgets)
			return res, err
		}
	}
	return protocol.RenderResult{}, fmt.Errorf("%w: %s does not declare slot %s/%s", protocol.ErrPermissionDenied, r.PluginID, r.Request.Slot, r.Request.SlotID)
}

// InvokeAction runs a declared action after role, permission and confirmation checks.
func (u *UI) InvokeAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	p, err := u.enabled(r.PluginID)
	if err != nil {
		return protocol.ActionResult{}, err
	}
	var decl *manifest.ActionDecl
	for i := range p.Manifest.Contributes.Actions {
		if p.Manifest.Contributes.Actions[i].ID == r.Request.Action {
			decl = &p.Manifest.Contributes.Actions[i]
		}
	}
	r.Request.Ticket = ""
	if decl == nil {
		return protocol.ActionResult{}, fmt.Errorf("%w: %s does not declare action %s", protocol.ErrPermissionDenied, r.PluginID, r.Request.Action)
	}
	if !roleOK(r.Request.User.Role, decl.MinRole) {
		return protocol.ActionResult{}, fmt.Errorf("%w: action %s needs role %s", protocol.ErrPermissionDenied, decl.ID, decl.MinRole)
	}
	if decl.Permission != "" {
		var granted []manifest.Permission
		if u.reg != nil {
			granted, _, _ = u.reg.Granted(r.PluginID)
		}
		if len(manifest.Missing(granted, []manifest.Permission{decl.Permission})) > 0 {
			return protocol.ActionResult{}, fmt.Errorf("%w: action %s needs permission %s", protocol.ErrPermissionDenied, decl.ID, decl.Permission)
		}
	}
	if decl.Mutating && !r.Request.Confirmed {
		return protocol.ActionResult{}, errors.New("confirmation required")
	}
	if info := manifest.InfoOf(decl.Permission); info.Ticketed() {
		if err := u.mint(&r, decl, info); err != nil {
			if r.Via == "fleet" && u.actions != nil {
				u.auditRefusedMint(r, decl, err)
			}
			return protocol.ActionResult{}, err
		}
	}
	res, err := u.caller.InvokeAction(context.Background(), r.PluginID, r.Request)
	u.rows.invalidate(r.PluginID)
	res.Widgets = u.hideProtected(p, r.Request.Context.Container, res.Widgets)
	return res, err
}

// uiTarget is what a ticketed action acts on: the slot's container, else the target param, else the host.
func uiTarget(info manifest.PermInfo, container string, params map[string]string) string {
	target := container
	if target == "" {
		target = params["target"]
	}
	if target == "" || info.Targets == "" && params["target"] == "" {
		target = "host"
	}
	return target
}

// ActionRefusal says why the host would refuse a ticketed container action as protected, without calling the plugin.
func (u *UI) ActionRefusal(r plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
	p, err := u.enabled(r.PluginID)
	if err != nil {
		return plugin.ActionRefusalResult{}, err
	}
	decl, ok := p.Manifest.ActionDecl(r.Action)
	if !ok {
		return plugin.ActionRefusalResult{}, fmt.Errorf("%w: %s does not declare action %s", protocol.ErrPermissionDenied, r.PluginID, r.Action)
	}
	info := manifest.InfoOf(decl.Permission)
	if decl.Permission == "" || !info.Ticketed() || info.Targets != "containers" || u.why == nil {
		return plugin.ActionRefusalResult{}, nil
	}
	reason, never, err := u.why(decl.Permission, uiTarget(info, r.Container, r.Params))
	if err != nil {
		return plugin.ActionRefusalResult{}, err
	}
	return plugin.ActionRefusalResult{Reason: reason, NeverStarted: never}, nil
}

func (u *UI) refused(p plugin.Installed, action, container string, params map[string]string) bool {
	decl, ok := p.Manifest.ActionDecl(action)
	if !ok || u.refuses == nil {
		return false
	}
	info := manifest.InfoOf(decl.Permission)
	if decl.Permission == "" || !info.Ticketed() || info.Targets == "" {
		return false
	}
	return u.refuses(decl.Permission, uiTarget(info, container, params))
}

// hideProtected drops ticketed actions whose target the host would refuse as protected, so no confirm line names such a target; Begin still decides.
func (u *UI) hideProtected(p plugin.Installed, container string, ws []protocol.Widget) []protocol.Widget {
	if u.refuses == nil || len(ws) == 0 {
		return ws
	}
	out := ws[:0]
	for _, w := range ws {
		switch {
		case w.Kind == protocol.WidgetAction && w.Action != nil && u.refused(p, w.Action.Action, container, w.Action.Params):
			continue
		case w.Kind == protocol.WidgetForm && w.Form != nil && u.refused(p, w.Form.Action, container, nil):
			continue
		case w.Kind == protocol.WidgetTable && w.Table != nil:
			t := w.Table
			for i := range t.RowActions {
				if i >= len(t.RowTargets) {
					break
				}
				t.RowActions[i] = slices.DeleteFunc(t.RowActions[i], func(id string) bool {
					return u.refused(p, id, "", map[string]string{"target": t.RowTargets[i]})
				})
			}
		}
		out = append(out, w)
	}
	return out
}

// maxUserName caps the admin name written into a ticket and its audit line.
const maxUserName = 64

// validUserName accepts valid UTF-8 of printable runes, at most maxUserName bytes.
func validUserName(s string) bool {
	if s == "" || len(s) > maxUserName || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func printable(s string) bool {
	if s == "" || len(s) > maxFieldLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// auditRefusedMint records a relayed click this node refused, under the same cap as the other refusals.
func (u *UI) auditRefusedMint(r protocol.UIActionRequest, decl *manifest.ActionDecl, err error) {
	name := r.Request.User.Name
	if !validUserName(name) {
		name = "unknown"
	}
	u.actions.refused(Call{Plugin: r.PluginID, Perm: decl.Permission, Verb: decl.Verb, Target: r.Target}, name, "fleet", err, u.actions.d.Now())
}

func (u *UI) mint(r *protocol.UIActionRequest, decl *manifest.ActionDecl, info manifest.PermInfo) error {
	req := &r.Request
	if req.User.Role != manifest.RoleAdmin || req.User.Name == "" {
		return denied("action %s needs an admin", decl.ID)
	}
	if !validUserName(req.User.Name) {
		return denied("action %s has a user name that is too long or has characters that are not printable", decl.ID)
	}
	if !req.Confirmed {
		return errors.New("confirmation required")
	}
	target := uiTarget(info, req.Context.Container, req.Params)
	if !printable(target) {
		return denied("action %s has a target that is empty, too long or not printable ASCII", decl.ID)
	}
	if u.actions == nil || decl.Verb == "" {
		return denied("action %s cannot be authorised", decl.ID)
	}
	if r.Permission != decl.Permission || r.Verb != decl.Verb || r.Target != target {
		return protocol.ErrActionMismatch
	}
	sc, ok, now := u.actions.Grant(r.PluginID)
	granted, has := sc.Perms[decl.Permission]
	if !ok || !has || len(info.Verbs) > 0 && (!slices.Contains(info.Verbs, decl.Verb) || !granted.AllowsVerb(decl.Verb)) ||
		info.Targets != "" && target != "host" && !manifest.TargetMatch(granted.Targets, target, true) {
		return denied("action %s is outside what %s was granted", decl.ID, r.PluginID)
	}
	if info.Tier == manifest.TierCritical {
		age := now.Sub(time.Unix(r.Reauth, 0))
		if r.Reauth <= 0 || age > protocol.ReauthWindow || age < -5*time.Second {
			return protocol.ErrReauthRequired
		}
		name := ""
		if u.node != nil {
			name = u.node()
		}
		if name == "" || r.TypedHost != name {
			return typedHostError(name)
		}
	}
	via := r.Via
	if via == "" {
		via = "web"
	}
	tok, err := u.actions.Mint(Ticket{Plugin: r.PluginID, Perm: decl.Permission, Verb: decl.Verb, Target: target, User: req.User.Name, Via: via})
	if err != nil {
		return err
	}
	req.Ticket = tok
	return nil
}

type typedHostError string

func (e typedHostError) Error() string {
	return fmt.Sprintf("type the host name %q to confirm", string(e))
}
func (e typedHostError) Is(t error) bool { return t == protocol.ErrTypedHost }
