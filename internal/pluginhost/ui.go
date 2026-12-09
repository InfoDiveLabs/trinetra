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
)

// UI renders plugin slots and runs plugin actions after checking the manifest's declarations.
type UI struct {
	inventory func() plugin.Inventory
	caller    *Caller
	reg       *Registrar
	actions   *Actions
	node      func() string
}

var _ plugin.UI = (*UI)(nil)

// NewUI returns a UI over the inventory, caller and registrar.
func NewUI(inv func() plugin.Inventory, c *Caller, r *Registrar, a *Actions, node func() string) *UI {
	return &UI{inventory: inv, caller: c, reg: r, actions: a, node: node}
}

func (u *UI) enabled(id string) (plugin.Installed, error) {
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return plugin.Installed{}, plugin.ErrUnavailable
	}
	p, ok := inv.Get(id)
	if !ok || p.State != plugin.StateEnabled {
		return plugin.Installed{}, fmt.Errorf("%w: %s is not enabled", plugin.ErrPermissionDenied, id)
	}
	return p, nil
}

func roleOK(have, need plugin.Role) bool {
	if need == "" {
		need = plugin.RoleViewer
	}
	return plugin.RoleRank(have) >= plugin.RoleRank(need)
}

// Slots lists the enabled plugins' declarations for slot.
func (u *UI) Slots(slot plugin.Slot) ([]plugin.SlotOffer, error) {
	var inv plugin.Inventory
	if u.inventory != nil {
		inv = u.inventory()
	}
	if inv == nil {
		return nil, plugin.ErrUnavailable
	}
	var out []plugin.SlotOffer
	for _, p := range inv.Enabled() {
		for _, d := range p.Manifest.Contributes.Slots {
			if d.Slot != slot {
				continue
			}
			min := d.MinRole
			if min == "" {
				min = plugin.RoleViewer
			}
			out = append(out, plugin.SlotOffer{PluginID: p.ID, PluginName: p.Manifest.Name, Slot: d.Slot, SlotID: d.ID, Title: d.Title, MinRole: min})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].SlotID < out[j].SlotID
	})
	return out, nil
}

// RenderSlot asks the plugin to render a slot it declared, for a user whose role suffices.
func (u *UI) RenderSlot(r plugin.UIRequest) (plugin.RenderResult, error) {
	if r.Request.Slot.HostRendered() {
		return plugin.RenderResult{}, fmt.Errorf("slot %s is rendered by the host, not by the plugin", r.Request.Slot)
	}
	p, err := u.enabled(r.PluginID)
	if err != nil {
		return plugin.RenderResult{}, err
	}
	for _, d := range p.Manifest.Contributes.Slots {
		if d.Slot == r.Request.Slot && d.ID == r.Request.SlotID {
			if !roleOK(r.Request.User.Role, d.MinRole) {
				return plugin.RenderResult{}, fmt.Errorf("%w: slot %s needs role %s", plugin.ErrPermissionDenied, d.ID, d.MinRole)
			}
			return u.caller.RenderSlot(context.Background(), r.PluginID, r.Request)
		}
	}
	return plugin.RenderResult{}, fmt.Errorf("%w: %s does not declare slot %s/%s", plugin.ErrPermissionDenied, r.PluginID, r.Request.Slot, r.Request.SlotID)
}

// InvokeAction runs a declared action after role, permission and confirmation checks.
func (u *UI) InvokeAction(r plugin.UIActionRequest) (plugin.ActionResult, error) {
	p, err := u.enabled(r.PluginID)
	if err != nil {
		return plugin.ActionResult{}, err
	}
	var decl *plugin.ActionDecl
	for i := range p.Manifest.Contributes.Actions {
		if p.Manifest.Contributes.Actions[i].ID == r.Request.Action {
			decl = &p.Manifest.Contributes.Actions[i]
		}
	}
	r.Request.Ticket = ""
	if decl == nil {
		return plugin.ActionResult{}, fmt.Errorf("%w: %s does not declare action %s", plugin.ErrPermissionDenied, r.PluginID, r.Request.Action)
	}
	if !roleOK(r.Request.User.Role, decl.MinRole) {
		return plugin.ActionResult{}, fmt.Errorf("%w: action %s needs role %s", plugin.ErrPermissionDenied, decl.ID, decl.MinRole)
	}
	if decl.Permission != "" {
		var granted []plugin.Permission
		if u.reg != nil {
			granted, _, _ = u.reg.Granted(r.PluginID)
		}
		if len(plugin.Missing(granted, []plugin.Permission{decl.Permission})) > 0 {
			return plugin.ActionResult{}, fmt.Errorf("%w: action %s needs permission %s", plugin.ErrPermissionDenied, decl.ID, decl.Permission)
		}
	}
	if decl.Mutating && !r.Request.Confirmed {
		return plugin.ActionResult{}, errors.New("confirmation required")
	}
	if info := plugin.InfoOf(decl.Permission); info.Ticketed() {
		if err := u.mint(&r, decl, info); err != nil {
			if r.Via == "fleet" && u.actions != nil {
				u.auditRefusedMint(r, decl, err)
			}
			return plugin.ActionResult{}, err
		}
	}
	return u.caller.InvokeAction(context.Background(), r.PluginID, r.Request)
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
func (u *UI) auditRefusedMint(r plugin.UIActionRequest, decl *plugin.ActionDecl, err error) {
	name := r.Request.User.Name
	if !validUserName(name) {
		name = "unknown"
	}
	u.actions.refused(Call{Plugin: r.PluginID, Perm: decl.Permission, Verb: decl.Verb, Target: r.Target}, name, "fleet", err, u.actions.d.Now())
}

func (u *UI) mint(r *plugin.UIActionRequest, decl *plugin.ActionDecl, info plugin.PermInfo) error {
	req := &r.Request
	if req.User.Role != plugin.RoleAdmin || req.User.Name == "" {
		return denied("action %s needs an admin", decl.ID)
	}
	if !validUserName(req.User.Name) {
		return denied("action %s has a user name that is too long or has characters that are not printable", decl.ID)
	}
	if !req.Confirmed {
		return errors.New("confirmation required")
	}
	target := req.Context.Container
	if target == "" {
		target = req.Params["target"]
	}
	if target == "" || info.Targets == "" && req.Params["target"] == "" {
		target = "host"
	}
	if !printable(target) {
		return denied("action %s has a target that is empty, too long or not printable ASCII", decl.ID)
	}
	if u.actions == nil || decl.Verb == "" {
		return denied("action %s cannot be authorised", decl.ID)
	}
	if r.Permission != decl.Permission || r.Verb != decl.Verb || r.Target != target {
		return plugin.ErrActionMismatch
	}
	sc, ok, now := u.actions.Grant(r.PluginID)
	granted, has := sc.Perms[decl.Permission]
	if !ok || !has || len(info.Verbs) > 0 && (!slices.Contains(info.Verbs, decl.Verb) || !granted.AllowsVerb(decl.Verb)) ||
		info.Targets != "" && target != "host" && !plugin.TargetMatch(granted.Targets, target, true) {
		return denied("action %s is outside what %s was granted", decl.ID, r.PluginID)
	}
	if info.Tier == plugin.TierCritical {
		age := now.Sub(time.Unix(r.Reauth, 0))
		if r.Reauth <= 0 || age > plugin.ReauthWindow || age < -5*time.Second {
			return plugin.ErrReauthRequired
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
func (e typedHostError) Is(t error) bool { return t == plugin.ErrTypedHost }
