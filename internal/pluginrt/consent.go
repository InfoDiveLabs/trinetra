package pluginrt

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// EnablePolicy is the host's rule for what a new consent may grant.
type EnablePolicy struct {
	AllowUnverified     bool
	UnverifiedMaxRisk   plugin.Tier
	AcceptPushedControl bool
}

// CheckEnable validates req against rec and pol and returns the consent to record.
func CheckEnable(rec plugin.Installed, req plugin.EnableRequest, pol EnablePolicy, now int64) (plugin.ConsentRecord, error) {
	version, trust, perms, mf, sha := rec.Version, rec.Trust, rec.Manifest.Permissions, rec.Manifest, rec.PackageSHA256
	if req.Pending {
		if rec.Pending == nil {
			return plugin.ConsentRecord{}, fmt.Errorf("plugin %s has no pending update", rec.ID)
		}
		version, trust, perms, mf, sha = rec.Pending.Version, rec.Pending.Trust, rec.Pending.Manifest.Permissions, rec.Pending.Manifest, rec.Pending.PackageSHA256
	}
	unverified := trust != plugin.TrustVerified && trust != plugin.TrustFirstParty
	if unverified {
		if !pol.AllowUnverified {
			return plugin.ConsentRecord{}, plugin.ErrUnverifiedDisallowed
		}
		if !req.AcknowledgedRisk {
			return plugin.ConsentRecord{}, fmt.Errorf("%w: %s is unverified; the risk must be acknowledged", plugin.ErrConsentRequired, rec.ID)
		}
	}
	if missing := plugin.Missing(req.Accepted, perms); len(missing) > 0 {
		names := make([]string, len(missing))
		for i, p := range missing {
			names[i] = string(p)
		}
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s requires %s", plugin.ErrConsentRequired, rec.ID, strings.Join(names, ", "))
	}
	if want := plugin.ConsentDigest(mf, mf.Permissions, sha); req.ConsentDigest != want && (req.ConsentDigest != "" || plugin.HasConsentDetails(mf)) {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s changed or was not shown with its scope; review the permissions again (consent digest %s)", plugin.ErrConsentRequired, rec.ID, want)
	}
	top := plugin.MaxTier(perms)
	if unverified && top > pol.UnverifiedMaxRisk {
		p := highestPerm(perms)
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s is unverified and asks for %s (%s); this host grants unverified plugins at most %s (plugins.unverified_max_risk)",
			plugin.ErrRiskCapped, rec.ID, p, plugin.InfoOf(p).Tier, pol.UnverifiedMaxRisk)
	}
	if unverified && top >= plugin.TierHigh && req.TypedID != rec.ID {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: type the plugin id %q to confirm", plugin.ErrConsentRequired, rec.ID)
	}
	if strings.HasPrefix(req.Via, "fleet:") && top >= plugin.TierHigh && !pol.AcceptPushedControl {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s", plugin.ErrPushedControl, PushedControlMsg)
	}
	scope, err := scopeWithTargets(mf.Scope(), perms, req.Targets)
	if err != nil {
		return plugin.ConsentRecord{}, err
	}
	granted := append([]plugin.Permission(nil), perms...)
	sort.Slice(granted, func(i, j int) bool { return granted[i] < granted[j] })
	return plugin.ConsentRecord{Time: now, Actor: req.Actor, Via: req.Via, Version: version,
		Permissions: granted, Unverified: unverified, Scope: scope}, nil
}

// PushedControlMsg is why a node refuses a pushed plugin that can change the host.
const PushedControlMsg = "this node does not accept pushed plugins that can change the host (plugins.accept_pushed_control is false)"

func highestPerm(perms []plugin.Permission) plugin.Permission {
	var best plugin.Permission
	for _, p := range perms {
		if best == "" || plugin.InfoOf(p).Tier > plugin.InfoOf(best).Tier || plugin.InfoOf(p).Tier == plugin.InfoOf(best).Tier && p < best {
			best = p
		}
	}
	return best
}

// scopeWithTargets is scope with ts recorded on each permission; every key of ts must be one of perms and take targets.
func scopeWithTargets(scope plugin.Scope, perms []plugin.Permission, ts map[plugin.Permission][]string) (plugin.Scope, error) {
	for p, list := range ts {
		if !containsPermission(perms, p) || plugin.InfoOf(p).Targets == "" {
			return plugin.Scope{}, fmt.Errorf("targets given for %s, which this plugin does not request or which takes no targets", p)
		}
		if err := plugin.ValidTargets(p, list); err != nil {
			return plugin.Scope{}, err
		}
		if len(list) == 0 {
			continue
		}
		if scope.Perms == nil {
			scope.Perms = map[plugin.Permission]plugin.PermScope{}
		}
		ps := scope.Perms[p]
		ps.Targets = slices.Clone(list)
		scope.Perms[p] = ps
	}
	return scope, nil
}

// PlanUpdate returns the permissions next adds over the current grant, including those whose scope it widens.
func PlanUpdate(cur plugin.Installed, next plugin.Manifest) []plugin.Permission {
	out := plugin.Missing(cur.Granted, next.Permissions)
	for _, p := range plugin.ScopeWidened(cur.GrantedScope, next.Scope()) {
		if !containsPermission(out, p) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
