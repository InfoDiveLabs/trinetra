package web

import (
	"cmp"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func integrationsMutation(d Deps, next http.HandlerFunc) http.HandlerFunc {
	return requireRole(RoleAdmin, d, func(w http.ResponseWriter, r *http.Request) {
		requireCSRF(next).ServeHTTP(w, r)
	})
}

func pluginManager(d Deps) plugin.Manager {
	if d.Plugins == nil {
		return nil
	}
	return d.Plugins()
}

type integrationRow struct {
	plugin.Status
	TrustLabel  string
	TrustClass  string
	StateLabel  string
	HealthLabel string
	HealthClass string
}

func trustBadge(t plugin.Trust) (label, class string) {
	switch t {
	case plugin.TrustUnverified:
		return "Unverified", "warn"
	case plugin.TrustDev:
		return "Dev", "warn"
	}
	return "Verified", "ok"
}

// attention ranks a card: failing first, then degraded or stopped, then a pending update, then the rest.
func (r integrationRow) attention() int {
	switch {
	case r.State == plugin.StateRevoked || r.State == plugin.StateFailed || r.HealthLabel == "error":
		return 0
	case r.HealthLabel == "degraded" || r.HealthLabel == "stopped":
		return 1
	case r.Pending != nil:
		return 2
	}
	return 3
}

func newIntegrationRow(st plugin.Status) integrationRow {
	row := integrationRow{Status: st, StateLabel: string(st.State)}
	row.TrustLabel, row.TrustClass = trustBadge(st.Trust)
	switch {
	case st.State != plugin.StateEnabled:
		row.HealthLabel = "not running"
	case !st.Running:
		row.HealthLabel, row.HealthClass = "stopped", "crit"
	case !st.Health.Connected:
		row.HealthLabel, row.HealthClass = "starting", "warn"
	case st.Health.Status.State == "error":
		row.HealthLabel, row.HealthClass = "error", "crit"
	case st.Health.Status.State == "degraded":
		row.HealthLabel, row.HealthClass = "degraded", "warn"
	default:
		row.HealthLabel, row.HealthClass = "healthy", "ok"
	}
	return row
}

type IntegrationsPageData struct {
	PageData
	Unavailable   bool
	Installed     []integrationRow
	Available     []plugin.CatalogEntry
	CatalogStale  bool
	CatalogNote   string
	NotConfigured bool
	Flash         string
	FlashErr      bool
}

func resolveIntegrationsFlash(r *http.Request) (string, bool) {
	switch r.URL.Query().Get("flash") {
	case "refreshed":
		return "Catalog refreshed.", false
	case "refresh-error":
		return "The catalog could not be refreshed.", true
	case "install-error":
		return "The plugin could not be installed. See the daemon log for details.", true
	case "install-bad-ref":
		return "Enter a catalog id (optionally id@version) or an https:// URL.", true
	case "install-unverified":
		return "Unverified plugins are disabled on this host (plugins.allow_unverified).", true
	case "install-no-provider":
		return "A capability this plugin needs has no verified provider. Install a verified provider first.", true
	case "updated":
		return "Update check finished.", false
	case "update-error":
		return "The update failed. See the daemon log for details.", true
	}
	return "", false
}

func buildIntegrationsPageData(r *http.Request, d Deps) IntegrationsPageData {
	data := IntegrationsPageData{PageData: newPageData(r, d, "Integrations", "Plugins that extend Trinetra")}
	data.Flash, data.FlashErr = resolveIntegrationsFlash(r)
	m := pluginManager(d)
	if m == nil {
		data.Unavailable = true
		return data
	}
	list, err := m.List()
	if err != nil {
		webLog.Warnf("web: plugin list: %v", err)
	}
	installed := map[string]bool{}
	for _, st := range list {
		installed[st.ID] = true
		data.Installed = append(data.Installed, newIntegrationRow(st))
	}
	slices.SortStableFunc(data.Installed, func(a, b integrationRow) int {
		return cmp.Or(cmp.Compare(a.attention(), b.attention()), cmp.Compare(strings.ToLower(a.Manifest.Name), strings.ToLower(b.Manifest.Name)))
	})
	cat, err := m.Catalog(false)
	switch {
	case errors.Is(err, protocol.ErrNoRegistryKeys):
		data.NotConfigured = true
	case err != nil:
		webLog.Warnf("web: plugin catalog: %v", err)
		data.CatalogNote = "The catalog could not be loaded."
	default:
		data.CatalogStale = cat.Stale
		for _, e := range cat.Entries {
			if !installed[e.ID] {
				data.Available = append(data.Available, e)
			}
		}
	}
	return data
}

func renderIntegrationsPageStatus(w http.ResponseWriter, page string, data any, status int) error {
	tmpl, err := template.New("base.html").Funcs(funcMap).
		ParseFS(templatesFS, "templates/base.html", "templates/plugin_picker.html", "templates/"+page)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	return tmpl.ExecuteTemplate(w, "base.html", data)
}

func integrationsPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := renderIntegrationsPageStatus(w, "integrations.html", buildIntegrationsPageData(r, d), http.StatusOK); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func redirectIntegrations(w http.ResponseWriter, r *http.Request, target, flash string) {
	if flash != "" {
		target += "?" + url.Values{"flash": {flash}}.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// validInstallRef accepts a catalog id (id or id@version) or an https URL; local paths are CLI only.
func validInstallRef(ref string) bool {
	if strings.HasPrefix(ref, "https://") {
		u, err := url.Parse(ref)
		return err == nil && u.Host != "" && !strings.ContainsAny(ref, " \t\r\n")
	}
	id, ver, hasVer := strings.Cut(ref, "@")
	if !manifest.IDPattern.MatchString(id) {
		return false
	}
	return !hasVer || (ver != "" && !strings.ContainsAny(ver, "/\\ ") && !strings.Contains(ver, ".."))
}

func integrationsInstallHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		if m == nil {
			redirectIntegrations(w, r, "/integrations", "install-error")
			return
		}
		ref := strings.TrimSpace(r.FormValue("ref"))
		if !validInstallRef(ref) {
			redirectIntegrations(w, r, "/integrations", "install-bad-ref")
			return
		}
		plan, err := m.Plan(ref)
		if err != nil {
			webLog.Warnf("web: plugin plan %q: %v", ref, err)
			redirectIntegrations(w, r, "/integrations", planErrFlash(err))
			return
		}
		if len(plan.Steps) > 1 || len(plan.Choices) > 0 {
			renderInstallPlan(w, r, d, ref, plan)
			return
		}
		pin := ""
		if len(plan.Steps) == 1 {
			pin = plan.Steps[0].SHA256
		}
		res, err := m.Install(plugin.InstallRequest{Ref: ref, Actor: auditUser(r), Via: "web", ExpectSHA256: pin, TypedID: r.FormValue("typed_id")})
		if err != nil {
			webLog.Errorf("web: plugin install %q: %v", ref, err)
			redirectIntegrations(w, r, "/integrations", planErrFlash(err))
			return
		}
		logAudit(d, r, "plugin.install", res.ID, "", res.Version)
		http.Redirect(w, r, "/integrations/"+url.PathEscape(res.ID), http.StatusSeeOther)
	}
}

func integrationsRefreshHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := pluginManager(d)
		if m == nil {
			redirectIntegrations(w, r, "/integrations", "refresh-error")
			return
		}
		if _, err := m.Catalog(true); err != nil && !errors.Is(err, protocol.ErrNoRegistryKeys) {
			webLog.Warnf("web: plugin catalog refresh: %v", err)
			redirectIntegrations(w, r, "/integrations", "refresh-error")
			return
		}
		redirectIntegrations(w, r, "/integrations", "refreshed")
	}
}

func integrationsUpdateHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			redirectIntegrations(w, r, "/integrations", "update-error")
			return
		}
		res, err := m.Update(plugin.UpdateRequest{ID: id, Actor: auditUser(r), Via: "web"})
		if err != nil {
			webLog.Errorf("web: plugin update %q: %v", id, err)
			redirectIntegrations(w, r, "/integrations", "update-error")
			return
		}
		logAudit(d, r, "plugin.update", id, "", "")
		flash := "updated"
		for _, u := range res {
			if len(u.NeedsConsent) > 0 || len(u.NeedsPlacements) > 0 || u.Pending {
				http.Redirect(w, r, "/integrations/"+url.PathEscape(id)+"/enable?pending=1", http.StatusSeeOther)
				return
			}
			if u.NeedsEnable && u.Error == "" {
				flash = "updated-enable"
			}
		}
		target := "/integrations"
		if flash == "updated-enable" {
			target += "/" + url.PathEscape(id)
		}
		redirectIntegrations(w, r, target, flash)
	}
}
