package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type providerOption struct {
	ID         string
	Name       string
	Unverified bool
}

type useRow struct {
	Capability string
	Title      string
	Provider   string
	State      string
	StateClass string
	Optional   bool
	Unverified bool
	Options    []providerOption
	Rebind     bool
}

type provideRow struct {
	Capability string
	Title      string
	Minor      int
	Official   bool
	Compared   bool
	Consumers  []string
	Unverified bool
}

type capsView struct {
	Uses     []useRow
	Provides []provideRow
	Affected []string
}

func capTitle(title, key string) string {
	if title != "" {
		return title
	}
	return key
}

func requirementClass(state string) string {
	switch state {
	case plugin.ReqBound:
		return "ok"
	case plugin.ReqChoose, plugin.ReqTooOld, plugin.ReqProviderDisabled:
		return "warn"
	}
	return ""
}

func buildCapsView(m plugin.Manager, st plugin.Status) capsView {
	var v capsView
	var others []plugin.Status
	if len(st.Requires) > 0 {
		list, err := m.List()
		if err != nil {
			webLog.Warnf("web: plugin list: %v", err)
		}
		for _, o := range list {
			if o.ID != st.ID && o.State == plugin.StateEnabled {
				others = append(others, o)
			}
		}
	}
	for _, q := range st.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		key := ref.Key()
		row := useRow{Capability: q.Capability, Title: capTitle(q.Title, key), Provider: q.Provider, State: q.State,
			StateClass: requirementClass(q.State), Optional: q.Optional, Unverified: q.Unverified}
		for _, o := range others {
			if o.ID == q.Provider {
				continue
			}
			for _, p := range o.Provides {
				if p.Capability == key && p.Minor >= ref.Minor {
					row.Options = append(row.Options, providerOption{ID: o.ID, Name: orDash(o.Manifest.Name), Unverified: isUnverifiedTrust(o.Trust)})
				}
			}
		}
		row.Rebind = q.Provider != "" && q.State != plugin.ReqTooOld
		v.Uses = append(v.Uses, row)
	}
	seen := map[string]bool{}
	for _, p := range st.Provides {
		v.Provides = append(v.Provides, provideRow{Capability: p.Capability, Title: capTitle(p.Title, p.Capability), Minor: p.Minor,
			Official: p.Official, Compared: p.Compared, Consumers: p.Consumers, Unverified: isUnverifiedTrust(st.Trust)})
		for _, c := range p.Consumers {
			if !seen[c] {
				seen[c] = true
				v.Affected = append(v.Affected, c)
			}
		}
	}
	sort.Strings(v.Affected)
	return v
}

func integrationBindHandler(d Deps) http.HandlerFunc {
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
		ref, err := manifest.ParseCapRef(r.PostForm.Get("capability"))
		provider := r.PostForm.Get("provider")
		if err != nil || !manifest.IDPattern.MatchString(provider) {
			http.Error(w, "choose a capability and a provider", http.StatusBadRequest)
			return
		}
		st, err := m.Get(id)
		if err != nil {
			renderPluginErr(w, r, d, err)
			return
		}
		action := "plugin.bind"
		for _, q := range st.Requires {
			if qr, err := manifest.ParseCapRef(q.Capability); err == nil && qr.Key() == ref.Key() && q.Provider != "" {
				action = "plugin.rebind"
			}
		}
		err = m.Bind(plugin.BindRequest{Consumer: id, Capability: ref.Key(), Provider: provider, Actor: auditUser(r), Via: "web"})
		if err != nil {
			webLog.Errorf("web: plugin bind %q %s -> %q: %v", id, ref.Key(), provider, err)
			redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "bind-error")
			return
		}
		logAudit(d, r, action, id, "", ref.Key()+" -> "+provider)
		redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "bound")
	}
}

type planCard struct {
	plugin.PlanStep
	TrustLabel string
	TrustClass string
	Perms      []permLine
	AlsoFor    string
	Root       bool
	Unverified bool
}

type PlanPageData struct {
	PageData
	Ref     string
	Cards   []planCard
	Choices []planChoiceView
	Multi   bool
	Digest  string
}

func buildPlanCards(plan plugin.InstallPlan) []planCard {
	cards := make([]planCard, len(plan.Steps))
	for i, s := range plan.Steps {
		c := planCard{PlanStep: s, Root: i == len(plan.Steps)-1, Unverified: isUnverifiedTrust(s.Trust)}
		c.TrustLabel, c.TrustClass = "Verified", "ok"
		if c.Unverified {
			c.TrustLabel, c.TrustClass = "Unverified", "warn"
		}
		for _, p := range s.Permissions {
			c.Perms = append(c.Perms, permLine{Name: string(p), Desc: manifest.Describe(p)})
		}
		for _, dl := range s.Details {
			name, detail, ok := strings.Cut(dl, ": ")
			if !ok {
				continue
			}
			info := manifest.InfoOf(manifest.Permission(name))
			v, isVerbs := vocabDetail(detail, "verbs: ", info.Verbs)
			if !isVerbs {
				v, _ = vocabDetail(detail, "flags: ", info.Flags)
			}
			detail = v
			if detail == "" {
				continue
			}
			for j := range c.Perms {
				if c.Perms[j].Name == name {
					if isVerbs {
						c.Perms[j].Desc = manifest.DescribeVerbs(manifest.Permission(name), strings.Split(strings.TrimPrefix(detail, "verbs: "), ", "))
					}
					c.Perms[j].Details = append(c.Perms[j].Details, detail)
				}
			}
		}
		cards[i] = c
	}
	return cards
}

// vocabDetail rewrites a "<prefix>a, b" detail line to keep only entries in vocab, or "" when none is; ok reports whether line has prefix.
func vocabDetail(line, prefix string, vocab []string) (string, bool) {
	v, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return line, false
	}
	var keep []string
	for _, e := range strings.Split(v, ", ") {
		if slices.Contains(vocab, e) && !slices.Contains(keep, e) {
			keep = append(keep, e)
		}
	}
	if len(keep) == 0 {
		return "", true
	}
	return prefix + strings.Join(keep, ", "), true
}

type planChoiceView struct {
	plugin.PlanChoice
	ConsumerName string
	Installed    bool
}

func buildPlanChoices(plan plugin.InstallPlan) []planChoiceView {
	out := make([]planChoiceView, len(plan.Choices))
	for i, c := range plan.Choices {
		out[i] = planChoiceView{PlanChoice: c, ConsumerName: c.Consumer}
		for _, s := range plan.Steps {
			if s.ID == c.Consumer {
				out[i].ConsumerName, out[i].Installed = orDash(s.Name), s.Installed
			}
		}
	}
	return out
}

func renderInstallPlan(w http.ResponseWriter, r *http.Request, d Deps, ref string, plan plugin.InstallPlan) {
	root := plan.Steps[len(plan.Steps)-1]
	data := PlanPageData{
		PageData: newPageData(r, d, "Install "+orDash(root.Name), "Review what this install brings"),
		Ref:      ref,
		Cards:    buildPlanCards(plan),
		Choices:  buildPlanChoices(plan),
		Multi:    len(plan.Steps) > 1,
		Digest:   plugin.DepsDigest(plan.Steps),
	}
	if err := renderIntegrationsPageStatus(w, "plugin_plan.html", data, http.StatusOK); err != nil {
		webLog.Errorf("web: render plan: %v", err)
	}
}

func integrationsInstallPlanHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		if m == nil {
			redirectIntegrations(w, r, "/integrations", "install-error")
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		ref := strings.TrimSpace(r.PostForm.Get("ref"))
		if !validInstallRef(ref) {
			redirectIntegrations(w, r, "/integrations", "install-bad-ref")
			return
		}
		if r.PostForm.Get("confirm_plan") == "" {
			http.Error(w, "confirm the plan to install", http.StatusBadRequest)
			return
		}
		plan, err := m.Plan(ref)
		if err != nil {
			webLog.Warnf("web: plugin plan %q: %v", ref, err)
			redirectIntegrations(w, r, "/integrations", planErrFlash(err))
			return
		}
		if len(plan.Steps) == 0 || plugin.DepsDigest(plan.Steps) != r.PostForm.Get("plan_digest") {
			http.Error(w, "the install plan changed since this page was shown; review it again", http.StatusConflict)
			return
		}
		last := len(plan.Steps) - 1
		for _, s := range plan.Steps[:last] {
			if isUnverifiedTrust(s.Trust) {
				http.Error(w, fmt.Sprintf("%s is not verified and is never installed automatically", s.ID), http.StatusBadRequest)
				return
			}
		}
		for _, s := range plan.Steps[:last] {
			redirect, err := installAndEnableStep(m, d, r, s, plan.Steps[last].ID)
			switch {
			case errors.Is(err, errPlanChanged):
				http.Error(w, s.ID+" "+err.Error(), http.StatusConflict)
				return
			case err != nil:
				webLog.Warnf("web: plugin plan step %q: %v", s.ID, err)
				redirectIntegrations(w, r, "/integrations", "install-error")
				return
			case redirect != "":
				http.Redirect(w, r, redirect, http.StatusSeeOther)
				return
			}
		}
		root := plan.Steps[last]
		res, err := m.Install(plugin.InstallRequest{Ref: ref, Actor: auditUser(r), Via: "web", ExpectSHA256: root.SHA256, TypedID: r.FormValue("typed_id")})
		if err != nil {
			webLog.Errorf("web: plugin install %q: %v", ref, err)
			redirectIntegrations(w, r, "/integrations", planErrFlash(err))
			return
		}
		logAudit(d, r, "plugin.install", res.ID, "", res.Version)
		target := "/integrations/" + url.PathEscape(res.ID)
		switch {
		case isUnverifiedTrust(res.Trust):
			http.Redirect(w, r, target+"/enable", http.StatusSeeOther)
		case res.Pending:
			http.Redirect(w, r, target+"/enable?pending=1", http.StatusSeeOther)
		case res.Updated || root.Installed:
			http.Redirect(w, r, target, http.StatusSeeOther)
		default:
			if err := enableAccepted(m, d, r, res.ID, root); err != nil {
				if errors.Is(err, errPlanChanged) {
					http.Error(w, res.ID+" "+err.Error(), http.StatusConflict)
					return
				}
				webLog.Errorf("web: plugin enable %q: %v", res.ID, err)
				renderEnableFailure(w, r, d, res.ID, err)
				return
			}
			redirectIntegrations(w, r, target, "enabled")
		}
	}
}

var errPlanChanged = errors.New("changed since you reviewed it; review again")

// installAndEnableStep installs a provider step pinned to its reviewed sha and enables it; a non-empty redirect means an update awaits consent.
func installAndEnableStep(m plugin.Manager, d Deps, r *http.Request, s plugin.PlanStep, root string) (redirect string, err error) {
	res, err := m.Install(plugin.InstallRequest{Ref: s.ID + "@" + s.Version, Actor: auditUser(r), Via: "web", RequireVerified: true, ExpectSHA256: s.SHA256})
	if err != nil {
		return "", err
	}
	logAudit(d, r, "plugin.install", res.ID, "", res.Version)
	switch {
	case res.Pending:
		return "/integrations/" + url.PathEscape(res.ID) + "/enable?" + url.Values{"pending": {"1"}, "paused": {root}}.Encode(), nil
	case res.Updated:
		return "", nil
	}
	return "", enableAccepted(m, d, r, res.ID, s)
}

// enableAccepted enables id with the permissions its installed manifest declares, once the installed package and its consent digest are the ones the plan showed.
func enableAccepted(m plugin.Manager, d Deps, r *http.Request, id string, s plugin.PlanStep) error {
	st, err := m.Get(id)
	if err != nil {
		return err
	}
	if !strings.EqualFold(st.PackageSHA256, s.SHA256) {
		return errPlanChanged
	}
	digest := plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, st.PackageSHA256)
	if digest != s.ConsentDigest && (s.ConsentDigest != "" || len(manifest.EffectivePlacements(st.Manifest)) > 0) {
		return errPlanChanged
	}
	if st.State == plugin.StateEnabled {
		return nil
	}
	perms := st.Manifest.Permissions
	if err := m.Enable(plugin.EnableRequest{ID: id, Actor: auditUser(r), Via: "web", Accepted: perms, ConsentDigest: digest, TypedID: r.FormValue("typed_id")}); err != nil {
		return err
	}
	names := make([]string, len(perms))
	for i, p := range perms {
		names[i] = string(p)
	}
	logAudit(d, r, "plugin.consent", id, "", strings.Join(names, ","))
	logAudit(d, r, "plugin.enable", id, "", st.Manifest.Version)
	return nil
}

func planErrFlash(err error) string {
	switch {
	case strings.Contains(err.Error(), "has no verified provider"):
		return "install-no-provider"
	case errors.Is(err, protocol.ErrUnverifiedDisallowed):
		return "install-unverified"
	}
	return "install-error"
}
