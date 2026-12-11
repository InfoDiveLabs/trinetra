package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type permLine struct {
	Name        string
	Tier        string
	Desc        string
	Picker      *pickerView
	Details     []string
	DetailLines []detailLine
}

type detailLine struct {
	Text    string
	Granted bool
}

func permLines(m manifest.Manifest, ps []manifest.Permission) []permLine {
	ls := plugin.ConsentLines(m, ps)
	out := make([]permLine, len(ls))
	for i, l := range ls {
		out[i] = permLine{Name: l.Name, Tier: l.Tier, Desc: l.Desc, Details: l.Details}
		for _, dl := range l.Details {
			out[i].DetailLines = append(out[i].DetailLines, detailLine{Text: dl})
		}
	}
	return out
}

// markGranted flags the detail lines of next that cur already holds.
func markGranted(next []permLine, cur []permLine) {
	for i := range next {
		for _, c := range cur {
			if c.Name != next[i].Name {
				continue
			}
			for j := range next[i].DetailLines {
				next[i].DetailLines[j].Granted = slices.Contains(c.Details, next[i].DetailLines[j].Text)
			}
		}
	}
}

// useDaemonBindGap makes consent text take the bind gap from the isolation line the daemon reports through d.Plugins; this process never probes the host, and an unreachable daemon shows the strongest note.
func useDaemonBindGap(d Deps) {
	plugin.HostBindGap = plugin.BindGapFrom(func() ([]plugin.Status, error) {
		m := pluginManager(d)
		if m == nil {
			return nil, errors.New("plugins are unavailable")
		}
		return m.List()
	})
}

type integrationPageOpts struct {
	Overlay   map[string]string
	Errs      manifest.FieldErrors
	Section   manifest.Slot
	Flash     string
	FlashErr  bool
	Force     bool
	ForceWhom []string
}

type IntegrationPageData struct {
	PageData
	Plugin       integrationRow
	Perms        []permLine
	Placements   []string
	Consents     []plugin.ConsentRecord
	Logs         []protocol.LogEntry
	Files        []manifest.FileDecl
	Settings     []configField
	AlertRules   []configField
	Flash        string
	FlashErr     bool
	NeedsConsent bool
	HasPending   bool
	Push         *pushView
	Targets      []permLine
	Caps         capsView
	ForceRemove  bool
	ForceWhom    []string
}

func renderPluginErr(w http.ResponseWriter, r *http.Request, d Deps, err error) {
	if errors.Is(err, protocol.ErrNotFound) {
		renderNotFound(w, r, d, "no such plugin")
		return
	}
	webLog.Errorf("web: plugin: %v", err)
	http.Error(w, "plugin manager error", http.StatusInternalServerError)
}

// flashReason makes err's text safe and short enough to show in a flash.
func flashReason(err error) string {
	msg := strings.TrimPrefix(err.Error(), protocol.ErrUnavailable.Error()+": ")
	msg = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || plugin.HasBidiOrC1(string(r)) {
			return -1
		}
		return r
	}, msg)
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "..."
	}
	return msg
}

// grantedTargets lists the granted permissions that take targets, each with a picker preselecting the current choice.
func grantedTargets(r *http.Request, d Deps, st plugin.Status) []permLine {
	if st.State != plugin.StateEnabled {
		return nil
	}
	var out []permLine
	inv := inventoryNames(r, d)
	for _, p := range st.Granted {
		if pv := buildPicker(p, inv, st.GrantedScope.Perms[p].Targets); pv != nil {
			out = append(out, permLine{Name: string(p), Tier: manifest.InfoOf(p).Tier.String(), Desc: manifest.DescribeVerbs(p, st.GrantedScope.Perms[p].Verbs), Picker: pv, Details: st.GrantedScope.Perms[p].Targets})
		}
	}
	return out
}

func renderEnableFailure(w http.ResponseWriter, r *http.Request, d Deps, id string, err error) {
	renderIntegrationDetail(w, r, d, id, integrationPageOpts{
		Flash:    "The plugin could not be enabled: " + flashReason(err),
		FlashErr: true,
	}, http.StatusUnprocessableEntity)
}

func resolveIntegrationFlash(r *http.Request) (string, bool) {
	switch r.URL.Query().Get("flash") {
	case "saved":
		return "Settings saved.", false
	case "enabled":
		return "Plugin enabled.", false
	case "disabled":
		return "Plugin disabled.", false
	case "updated-enable":
		return "Updated; the plugin is not enabled, so enable it to start it.", false
	case "enable-error":
		return "The plugin could not be enabled. See the daemon log for details.", true
	case "targets":
		return "Targets saved.", false
	case "pushed":
		return "Push started.", false
	case "bound":
		return "Provider bound.", false
	case "bind-error":
		return "The provider could not be bound. See the daemon log for details.", true
	case "push-error":
		return "The push failed. See the daemon log for details.", true
	}
	return "", false
}

func renderIntegrationDetail(w http.ResponseWriter, r *http.Request, d Deps, id string, opts integrationPageOpts, status int) {
	m := pluginManager(d)
	if m == nil {
		renderNotFound(w, r, d, "plugins are unavailable")
		return
	}
	st, err := m.Get(id)
	if err != nil {
		renderPluginErr(w, r, d, err)
		return
	}
	rc, err := m.Config(id)
	if err != nil {
		webLog.Warnf("web: plugin %s config: %v", id, err)
	}
	data := IntegrationPageData{
		PageData:   newPageData(r, d, st.Manifest.Name, "Integration details"),
		Plugin:     newIntegrationRow(st),
		Perms:      permLines(st.Manifest, st.Manifest.Permissions),
		Placements: plugin.PlacementLabels(st.Manifest),
		Consents:   st.Consents,
		Logs:       st.Health.RecentLogs,
		Files:      st.Manifest.Contributes.Files,
	}
	data.Title = orDash(st.Manifest.Name)
	if st.ID != "" && st.Manifest.Name == "" {
		data.Title = st.ID
	}
	data.Flash, data.FlashErr = resolveIntegrationFlash(r)
	if opts.Flash != "" {
		data.Flash, data.FlashErr = opts.Flash, opts.FlashErr
	}
	var settingsOverlay, alertOverlay map[string]string
	var settingsErrs, alertErrs manifest.FieldErrors
	switch opts.Section {
	case manifest.SlotSettingsForm:
		settingsOverlay, settingsErrs = opts.Overlay, opts.Errs
	case manifest.SlotAlertRules:
		alertOverlay, alertErrs = opts.Overlay, opts.Errs
	}
	data.Settings = buildConfigFields(rc, manifest.SlotSettingsForm, settingsOverlay, settingsErrs)
	data.AlertRules = buildConfigFields(rc, manifest.SlotAlertRules, alertOverlay, alertErrs)
	data.NeedsConsent = st.State != plugin.StateEnabled && st.State != plugin.StateRevoked && st.State != plugin.StateIncompatible
	data.HasPending = st.Pending != nil
	data.Push = buildPushView(r, d, m, st)
	data.Targets = grantedTargets(r, d, st)
	data.Caps = buildCapsView(m, st)
	data.ForceRemove, data.ForceWhom = opts.Force, opts.ForceWhom
	if err := renderIntegrationsPageStatus(w, "integration.html", data, status); err != nil {
		webLog.Errorf("web: render integration: %v", err)
	}
}

func integrationDetailHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		renderIntegrationDetail(w, r, d, r.PathValue("id"), integrationPageOpts{}, http.StatusOK)
	}
}

type ConsentPageData struct {
	PageData
	Plugin       integrationRow
	Perms        []permLine
	Groups       []tierGroup
	Unverified   bool
	Disallowed   bool
	NeedsTypedID bool
	CapNote      string
	Pending      bool
	Version      string
	Warning      []string
	Digest       string
	Placements   []string
	// NewPlacements are the labels of the placements a pending update adds; NewPerms says whether it asks for more than those.
	NewPlacements []string
	// PlacementRows is Placements with the ones a pending update adds marked, so "Appears in" is listed once.
	PlacementRows []placementRow
	NewPerms      bool
	Notes         []string
	Changes       *pendingChanges
	Paused        string
}

type placementRow struct {
	Label string
	New   bool
}

type pendingChanges struct {
	NewRequires     []string
	NewProvides     []string
	RemovedProvides []string
	Affected        []string
	Rebind          []string
}

func isUnverifiedTrust(t plugin.Trust) bool {
	return t != plugin.TrustVerified && t != plugin.TrustFirstParty
}

// consentTarget returns the permissions the user must accept, the trust being consented to and the manifest shown.
func consentTarget(st plugin.Status, pending bool) (perms []manifest.Permission, trust plugin.Trust, mf manifest.Manifest, ok bool) {
	if pending {
		if st.Pending == nil {
			return nil, "", manifest.Manifest{}, false
		}
		mf = st.Pending.Manifest
		if mf.Name == "" {
			mf.Name = st.Manifest.Name
		}
		if mf.Version == "" {
			mf.Version = st.Pending.Version
		}
		if mf.Publisher == "" {
			mf.Publisher = st.Manifest.Publisher
		}
		return st.Pending.NewPermissions, st.Pending.Trust, mf, true
	}
	return st.Manifest.Permissions, st.Trust, st.Manifest, true
}

func consentSHA(st plugin.Status, pending bool) string {
	if pending && st.Pending != nil {
		return st.Pending.PackageSHA256
	}
	return st.PackageSHA256
}

func integrationEnablePageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		st, err := m.Get(r.PathValue("id"))
		if err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		pending := r.URL.Query().Get("pending") == "1"
		perms, trust, mf, ok := consentTarget(st, pending)
		if !ok {
			renderNotFound(w, r, d, "no pending update")
			return
		}
		data := ConsentPageData{
			PageData:   newPageData(r, d, "Enable "+orDash(mf.Name), "Review what this plugin may do"),
			Plugin:     newIntegrationRow(st),
			Perms:      permLines(mf, perms),
			Pending:    pending,
			Version:    mf.Version,
			Digest:     plugin.ConsentDigest(mf, mf.Permissions, consentSHA(st, pending)),
			Placements: plugin.PlacementLabels(mf),
			Notes:      st.ConsentNotes,
		}
		if pending {
			data.Title, data.Sub = fmt.Sprintf("Review the %s %s → %s update", orDash(mf.Name), st.Manifest.Version, mf.Version), "Approve or decline what changes"
			data.Plugin.TrustLabel, data.Plugin.TrustClass = trustBadge(trust)
			data.NewPlacements = plugin.PlacementLabelsFor(mf, st.Pending.NewPlacements)
			data.NewPerms = len(perms) > 0 || len(data.NewPlacements) == 0
			markGranted(data.Perms, permLines(st.Manifest, st.Manifest.Permissions))
			if p := r.URL.Query().Get("paused"); manifest.IDPattern.MatchString(p) {
				data.Paused = p
			}
		}
		if p := st.Pending; pending && p != nil && len(p.NewRequires)+len(p.NewProvides)+len(p.RemovedProvides)+len(p.Rebind) > 0 {
			data.Changes = &pendingChanges{NewRequires: p.NewRequires, NewProvides: p.NewProvides, RemovedProvides: p.RemovedProvides, Affected: p.Affected, Rebind: p.Rebind}
		}
		for _, l := range data.Placements {
			data.PlacementRows = append(data.PlacementRows, placementRow{Label: l, New: slices.Contains(data.NewPlacements, l)})
		}
		attachPickers(data.Perms, inventoryNames(r, d), keptTargets(st))
		data.Groups = groupByTier(data.Perms)
		if isUnverifiedTrust(trust) {
			data.Unverified = true
			data.Disallowed = !d.Cfg().PluginsAllowUnverified()
			data.NeedsTypedID = manifest.MaxTier(mf.Permissions) >= manifest.TierHigh
			if limit, err := manifest.ParseTier(d.Cfg().PluginsUnverifiedMaxRisk()); err == nil && manifest.MaxTier(mf.Permissions) > limit {
				p := highestPerm(mf.Permissions)
				data.CapNote = fmt.Sprintf("This plugin asks for %s (%s). This host grants unverified plugins at most %s (plugins.unverified_max_risk).", p, manifest.InfoOf(p).Tier, limit)
			}
			data.Warning = []string{strings.ReplaceAll(manifest.RiskWarning(mf.Name, mf.Version, mf.Publisher), "\n", " ")}
		}
		if err := renderIntegrationsPageStatus(w, "plugin_consent.html", data, http.StatusOK); err != nil {
			webLog.Errorf("web: render consent: %v", err)
		}
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as, bs := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(as)
	sort.Strings(bs)
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func integrationEnableHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		st, err := m.Get(id)
		if err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		pending := r.PostForm.Get("pending") == "1"
		perms, trust, mf, ok := consentTarget(st, pending)
		if !ok {
			renderNotFound(w, r, d, "no pending update")
			return
		}
		if v, sent := r.PostForm["version"]; sent && (len(v) != 1 || v[0] != mf.Version) {
			http.Error(w, "the plugin changed since this page was shown; review it again", http.StatusConflict)
			return
		}
		if want, got := plugin.ConsentDigest(mf, mf.Permissions, consentSHA(st, pending)), r.PostForm.Get("consent_digest"); got != want && (got != "" || len(manifest.EffectivePlacements(mf)) > 0) {
			http.Error(w, "the plugin changed since this page was shown; review it again", http.StatusConflict)
			return
		}
		expected := make([]string, len(perms))
		for i, p := range perms {
			expected[i] = string(p)
		}
		ack := false
		typedID := r.PostForm.Get("typed_id")
		if isUnverifiedTrust(trust) {
			if !d.Cfg().PluginsAllowUnverified() {
				http.Error(w, "unverified plugins are disabled", http.StatusForbidden)
				return
			}
			if !sameSet(r.PostForm["accept"], expected) {
				http.Error(w, "every permission must be accepted", http.StatusBadRequest)
				return
			}
			if r.PostForm.Get("ack_risk") == "" {
				http.Error(w, "the risk acknowledgement is required", http.StatusBadRequest)
				return
			}
			if manifest.MaxTier(mf.Permissions) >= manifest.TierHigh && typedID != id {
				http.Error(w, "type the plugin id to confirm", http.StatusBadRequest)
				return
			}
			ack = true
		}
		accepted := perms
		if pending {
			accepted = mf.Permissions
		}
		targets := targetsFromForm(r.PostForm, mf.Permissions, false)
		if keptTargets(st) != nil {
			for p, ts := range targetsFromForm(r.PostForm, perms, true) {
				if targets == nil {
					targets = map[manifest.Permission][]string{}
				}
				targets[p] = ts
			}
		}
		err = m.Enable(plugin.EnableRequest{ID: id, Actor: auditUser(r), Via: "web", Accepted: accepted, AcknowledgedRisk: ack, Pending: pending, ConsentDigest: r.PostForm.Get("consent_digest"),
			Targets: targets, TypedID: typedID})
		if err != nil {
			webLog.Errorf("web: plugin enable %q: %v", id, err)
			if errors.Is(err, protocol.ErrUnverifiedDisallowed) {
				http.Error(w, "unverified plugins are disabled", http.StatusForbidden)
				return
			}
			if errors.Is(err, protocol.ErrRiskCapped) || errors.Is(err, protocol.ErrPushedControl) {
				http.Error(w, flashReason(err), http.StatusForbidden)
				return
			}
			renderEnableFailure(w, r, d, id, err)
			return
		}
		logAudit(d, r, "plugin.consent", id, "", strings.Join(expected, ","))
		logAudit(d, r, "plugin.enable", id, "", st.Manifest.Version)
		redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "enabled")
	}
}

func integrationTargetsHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		st, err := m.Get(id)
		if err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		ts := targetsFromForm(r.PostForm, st.Granted, true)
		changed := !reflect.DeepEqual(st.GrantedScope.WithTargets(ts), st.GrantedScope)
		err = m.SetTargets(plugin.SetTargetsRequest{ID: id, Targets: ts, Actor: auditUser(r), Via: "web"})
		var restart *plugin.ScopeRestartError
		if err != nil && !errors.As(err, &restart) {
			webLog.Errorf("web: plugin targets %q: %v", id, err)
			renderIntegrationDetail(w, r, d, id, integrationPageOpts{Flash: "The targets were not saved: " + flashReason(err), FlashErr: true}, http.StatusUnprocessableEntity)
			return
		}
		if changed {
			perms := make([]string, 0, len(ts))
			for p, list := range ts {
				perms = append(perms, string(p)+"="+strings.Join(list, ","))
			}
			sort.Strings(perms)
			logAudit(d, r, "plugin.scope", id, "", strings.Join(perms, " "))
		}
		if restart != nil {
			webLog.Errorf("web: plugin targets %q: %v", id, err)
			renderIntegrationDetail(w, r, d, id, integrationPageOpts{Flash: "The targets were saved, but the plugin could not be restarted with them and is now marked failed: " + flashReason(restart.Err) + ". Re-enable it to retry.", FlashErr: true}, http.StatusOK)
			return
		}
		redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "targets")
	}
}

func integrationDisableHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if err := m.Disable(id, auditUser(r), "web"); err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		logAudit(d, r, "plugin.disable", id, "", "")
		redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "disabled")
	}
}

// removeGuardText rewords the Manager's removal guard for the web and returns the consumers it names.
func removeGuardText(err error) (string, []string) {
	msg := strings.TrimPrefix(err.Error(), protocol.ErrRemoveGuard.Error()+": ")
	msg, _ = strings.CutSuffix(msg, "; uninstall them first or use --force")
	var consumers []string
	for _, part := range strings.Split(msg, "; ") {
		if _, list, ok := strings.Cut(part, " to: "); ok {
			for _, c := range strings.Split(list, ", ") {
				if c != "" && !slices.Contains(consumers, c) {
					consumers = append(consumers, c)
				}
			}
		}
	}
	sort.Strings(consumers)
	return msg + ". Uninstall them first, or remove it anyway and disable them.", consumers
}

func integrationRemoveHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if r.PostFormValue("force") == "1" {
			disabled, err := m.RemoveForce(id, auditUser(r), "web")
			if err != nil {
				renderPluginErr(w, r, d, err)
				return
			}
			logAudit(d, r, "plugin.remove", id, "", "forced; disabled: "+strings.Join(disabled, ","))
			http.Redirect(w, r, "/integrations", http.StatusSeeOther)
			return
		}
		if err := m.Remove(id, auditUser(r), "web"); err != nil {
			if errors.Is(err, protocol.ErrRemoveGuard) {
				msg, consumers := removeGuardText(err)
				renderIntegrationDetail(w, r, d, id, integrationPageOpts{
					Flash:     msg,
					FlashErr:  true,
					Force:     true,
					ForceWhom: consumers,
				}, http.StatusConflict)
				return
			}
			renderPluginErr(w, r, d, err)
			return
		}
		logAudit(d, r, "plugin.remove", id, "", "")
		http.Redirect(w, r, "/integrations", http.StatusSeeOther)
	}
}
