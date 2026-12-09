package pluginrt

import (
	"fmt"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// CheckEnable validates req against rec and returns the consent to record.
func CheckEnable(rec plugin.Installed, req plugin.EnableRequest, allowUnverified bool, now int64) (plugin.ConsentRecord, error) {
	version, trust, perms, mf, sha := rec.Version, rec.Trust, rec.Manifest.Permissions, rec.Manifest, rec.PackageSHA256
	if req.Pending {
		if rec.Pending == nil {
			return plugin.ConsentRecord{}, fmt.Errorf("plugin %s has no pending update", rec.ID)
		}
		version, trust, perms, mf, sha = rec.Pending.Version, rec.Pending.Trust, rec.Pending.Manifest.Permissions, rec.Pending.Manifest, rec.Pending.PackageSHA256
	}
	unverified := trust != plugin.TrustVerified && trust != plugin.TrustFirstParty
	if unverified {
		if !allowUnverified {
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
	granted := append([]plugin.Permission(nil), perms...)
	sort.Slice(granted, func(i, j int) bool { return granted[i] < granted[j] })
	return plugin.ConsentRecord{Time: now, Actor: req.Actor, Via: req.Via, Version: version,
		Permissions: granted, Unverified: unverified, Scope: mf.Scope()}, nil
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
