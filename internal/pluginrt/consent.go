package pluginrt

import (
	"fmt"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// EnablePolicy is the host's rule for what a new consent may grant.
type EnablePolicy struct {
	AllowUnverified     bool
	UnverifiedMaxRisk   manifest.Tier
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
			return plugin.ConsentRecord{}, protocol.ErrUnverifiedDisallowed
		}
		if !req.AcknowledgedRisk {
			return plugin.ConsentRecord{}, fmt.Errorf("%w: %s is unverified; the risk must be acknowledged", protocol.ErrConsentRequired, rec.ID)
		}
	}
	if missing := manifest.Missing(req.Accepted, perms); len(missing) > 0 {
		names := make([]string, len(missing))
		for i, p := range missing {
			names[i] = string(p)
		}
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s requires %s", protocol.ErrConsentRequired, rec.ID, strings.Join(names, ", "))
	}
	if len(manifest.Placements(mf)) > 0 {
		if err := mf.Validate(); err != nil {
			return plugin.ConsentRecord{}, fmt.Errorf("plugin %s: invalid manifest: %w", rec.ID, err)
		}
	}
	if want := plugin.ConsentDigest(mf, mf.Permissions, sha); req.ConsentDigest != want && (req.ConsentDigest != "" || plugin.HasConsentDetails(mf)) {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s changed or was not shown with its scope; review the permissions again (consent digest %s)", protocol.ErrConsentRequired, rec.ID, want)
	}
	top := manifest.MaxTier(perms)
	if unverified && top > pol.UnverifiedMaxRisk {
		p := highestPerm(perms)
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s is unverified and asks for %s (%s); this host grants unverified plugins at most %s (plugins.unverified_max_risk)",
			protocol.ErrRiskCapped, rec.ID, p, manifest.InfoOf(p).Tier, pol.UnverifiedMaxRisk)
	}
	if unverified && top >= manifest.TierHigh && req.TypedID != rec.ID {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: type the plugin id %q to confirm", protocol.ErrConsentRequired, rec.ID)
	}
	if strings.HasPrefix(req.Via, "fleet:") && top >= manifest.TierHigh && !pol.AcceptPushedControl {
		return plugin.ConsentRecord{}, fmt.Errorf("%w: %s", protocol.ErrPushedControl, PushedControlMsg)
	}
	if err := manifest.CheckTargets(perms, req.Targets); err != nil {
		return plugin.ConsentRecord{}, err
	}
	scope := mf.Scope().WithTargets(req.Targets)
	granted := append([]manifest.Permission(nil), perms...)
	sort.Slice(granted, func(i, j int) bool { return granted[i] < granted[j] })
	return plugin.ConsentRecord{Time: now, Actor: req.Actor, Via: req.Via, Version: version,
		Permissions: granted, Unverified: unverified, Scope: scope}, nil
}

// PushedControlMsg is why a node refuses a pushed plugin that can change the host.
const PushedControlMsg = "this node does not accept pushed plugins that can change the host (plugins.accept_pushed_control is false)"

func highestPerm(perms []manifest.Permission) manifest.Permission {
	var best manifest.Permission
	for _, p := range perms {
		if best == "" || manifest.InfoOf(p).Tier > manifest.InfoOf(best).Tier || manifest.InfoOf(p).Tier == manifest.InfoOf(best).Tier && p < best {
			best = p
		}
	}
	return best
}

// PlanUpdate returns the permissions next adds over the current grant, including those whose scope it widens, and the placements it adds; lowering host_api below 1.5 counts as adding every placement the plugin would still declare.
func PlanUpdate(cur plugin.Installed, next manifest.Manifest) (perms []manifest.Permission, placements []string) {
	perms = manifest.Missing(cur.Granted, next.Permissions)
	for _, p := range plugin.ScopeWidened(cur.GrantedScope, next.Scope()) {
		if !containsPermission(perms, p) {
			perms = append(perms, p)
		}
	}
	sort.Slice(perms, func(i, j int) bool { return perms[i] < perms[j] })
	nextPlaces := manifest.Placements(next)
	if nextPlaces == nil && len(cur.GrantedPlacements) > 0 {
		nextPlaces = manifest.PlacementsAs15(next)
	}
	return perms, plugin.PlacementsAdded(cur.GrantedPlacements, nextPlaces)
}
