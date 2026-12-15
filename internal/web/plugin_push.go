package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type pushView struct {
	Nodes      []protocol.NodeSummary
	Tags       []string
	Perms      []permLine
	Placements []string
	ShownPerms string
	Unverified bool
	Warning    []string
	States     []plugin.NodeState
	Deps       []plugin.PlanStep
	DepsDigest string
	Pickers    []permLine
	Gate       bool
	TypedID    bool
}

func buildPushView(r *http.Request, d Deps, m plugin.Manager, st plugin.Status) *pushView {
	isMaster, nodes := resolveMasterAndNodes(r, d)
	if !isMaster {
		return nil
	}
	pv := &pushView{Perms: permLines(st.Manifest, st.Manifest.Permissions), Placements: plugin.PlacementLabels(st.Manifest), ShownPerms: shownPermsFor(st.Manifest)}
	for _, l := range pv.Perms {
		if l.Picker = buildPicker(manifest.Permission(l.Name), nil, nil); l.Picker != nil {
			pv.Pickers = append(pv.Pickers, l)
		}
	}
	pv.Gate = manifest.MaxTier(st.Manifest.Permissions) >= manifest.TierHigh
	tags := map[string]bool{}
	for _, n := range nodes {
		if n.Self {
			continue
		}
		pv.Nodes = append(pv.Nodes, n)
		for _, t := range n.Tags {
			tags[t] = true
		}
	}
	for t := range tags {
		pv.Tags = append(pv.Tags, t)
	}
	sort.Strings(pv.Tags)
	if isUnverifiedTrust(st.Trust) {
		pv.Unverified = true
		pv.TypedID = pv.Gate
		pv.Warning = strings.Split(manifest.RiskWarningOn(st.Manifest.Name, st.Manifest.Version, st.Manifest.Publisher, "the nodes you select below"), "\n")
	}
	if pv2, err := m.Push(plugin.PushRequest{ID: st.ID, Preview: true, Actor: auditUser(r), Via: "web"}); err == nil {
		pv.Deps, pv.DepsDigest = pv2.Deps, pv2.DepsDigest
	}
	if states, err := m.NodeStates(st.ID); err == nil {
		pv.States = states
	}
	return pv
}

func integrationPushHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		m := pluginManager(d)
		if m == nil {
			renderNotFound(w, r, d, "plugins are unavailable")
			return
		}
		if isMaster, _ := resolveMasterAndNodes(r, d); !isMaster {
			renderNotFound(w, r, d, "not a fleet master")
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
		nodes, tag := r.PostForm["node"], strings.TrimSpace(r.PostForm.Get("tag"))
		remove := r.PostForm.Get("remove") == "1"
		if len(nodes) == 0 && tag == "" {
			http.Error(w, "choose at least one node or a tag", http.StatusBadRequest)
			return
		}
		if !remove && r.PostForm.Get("shown_perms") != shownPermsFor(st.Manifest) {
			renderIntegrationDetail(w, r, d, id, integrationPageOpts{
				Flash:    "This plugin's permissions changed since this page was loaded. Review the permissions below and push again.",
				FlashErr: true,
			}, http.StatusConflict)
			return
		}
		if !remove {
			if pv, err := m.Push(plugin.PushRequest{ID: id, Preview: true, Actor: auditUser(r), Via: "web"}); err == nil && len(pv.Deps) > 0 && r.PostForm.Get("confirm_deps") == "" {
				http.Error(w, "confirm the providers that are also installed on each node", http.StatusBadRequest)
				return
			}
		}
		req := plugin.PushRequest{ID: id, Nodes: nodes, Tag: tag, Actor: auditUser(r), Via: "web", Remove: remove, DepsDigest: r.PostForm.Get("deps_digest")}
		if !remove && isUnverifiedTrust(st.Trust) {
			if !d.Cfg().PluginsAllowUnverified() {
				http.Error(w, "unverified plugins are disabled", http.StatusForbidden)
				return
			}
			expected := make([]string, len(st.Manifest.Permissions))
			for i, p := range st.Manifest.Permissions {
				expected[i] = string(p)
			}
			if !sameSet(r.PostForm["accept"], expected) || r.PostForm.Get("ack_risk") == "" {
				http.Error(w, "every permission and the risk acknowledgement are required", http.StatusBadRequest)
				return
			}
			if manifest.MaxTier(st.Manifest.Permissions) >= manifest.TierHigh && r.PostForm.Get("typed_id") != id {
				http.Error(w, "type the plugin id to confirm", http.StatusBadRequest)
				return
			}
			req.AcknowledgedRisk, req.Accepted = true, st.Manifest.Permissions
		}
		if !remove {
			req.Targets, req.TypedID = targetsFromForm(r.PostForm, st.Manifest.Permissions, false), r.PostForm.Get("typed_id")
		}
		if _, err := m.Push(req); err != nil {
			webLog.Errorf("web: plugin push %q: %v", id, err)
			redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "push-error")
			return
		}
		target := strings.Join(nodes, ",")
		if tag != "" {
			target += " tag:" + tag
		}
		logAudit(d, r, "plugin.push", id, "", strings.TrimSpace(target))
		redirectIntegrations(w, r, "/integrations/"+url.PathEscape(id), "pushed")
	}
}

// shownPermsFor is a token over the permission names and their detail lines, so a changed scope is stale too.
func shownPermsFor(m manifest.Manifest) string {
	lines := permLines(m, m.Permissions)
	sort.Slice(lines, func(i, j int) bool { return lines[i].Name < lines[j].Name })
	h := sha256.New()
	for _, l := range lines {
		fmt.Fprintf(h, "%s\x00%s\x00", l.Name, strings.Join(l.Details, "\x01"))
	}
	for _, p := range manifest.EffectivePlacements(m) {
		fmt.Fprintf(h, "\x02placement %s\x00", p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
