package plugincheck

import (
	"fmt"
	"slices"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func resolveContract(cat capability.Catalog, own map[string]capability.Contract, key string, minor int) (capability.Contract, bool) {
	if cat != nil {
		if c, _, ok := cat.Contract(key, minor); ok {
			return c, true
		}
	}
	if c, ok := own[key]; ok && c.Minor >= minor {
		return c, true
	}
	return capability.Contract{}, false
}

// ResolveRequired maps each required capability key to its contract, from cat or the plugin's own.
func ResolveRequired(m manifest.Manifest, own map[string]capability.Contract, cat capability.Catalog) map[string]capability.Contract {
	out := map[string]capability.Contract{}
	for _, q := range m.Requires {
		r, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		if c, ok := resolveContract(cat, own, r.Key(), r.Minor); ok {
			out[r.Key()] = c
		}
	}
	return out
}

// Caps applies the capability rules of mode to a manifest and the contracts it ships; cat may be nil.
func Caps(m manifest.Manifest, contracts map[string]capability.Contract, cat capability.Catalog, mode Mode) []Finding {
	var fs []Finding
	add := func(rule, format string, a ...any) {
		fs = append(fs, Finding{Rule: rule, Msg: fmt.Sprintf(format, a...)})
	}
	provided := map[string]bool{}
	for _, p := range m.Provides {
		provided[p] = true
		if _, ok := contracts[p]; !ok {
			add("cap-contract-missing", "%s is provided but contracts/%s.json is missing", p, p)
		}
	}
	for _, q := range m.Requires {
		if r, err := manifest.ParseCapRef(q.Capability); err == nil && provided[r.Key()] {
			add("cap-self", "%s is both provided and required", r.Key())
		}
	}
	if err := manifest.CapsMinAPIError(m); err != nil {
		add("cap-api", "%v", err)
	}
	if mode == ModeHost {
		return fs
	}
	if mode == ModeRegistry && cat == nil && (len(m.Provides) > 0 || len(m.Requires) > 0) {
		add("cap-catalog", "provides and requires need the registry catalog to be checked against")
	}
	for _, p := range m.Provides {
		c, ok := contracts[p]
		if !ok || cat == nil {
			continue
		}
		if mode == ModeRegistry {
			if _, _, in := cat.Contract(p, c.Minor); !in {
				add("cap-unknown", "provides %s minor %d, which the catalog does not have", p, c.Minor)
				continue
			}
		}
		if why := drift(cat, c); why != "" {
			add("cap-contract-drift", "%s: %s", p, why)
		}
	}
	for _, q := range m.Requires {
		r, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		c, ok := resolveContract(cat, contracts, r.Key(), r.Minor)
		if !ok {
			if cat != nil {
				add("cap-unknown", "requires %s but the catalog has no such contract", q.Capability)
			}
			continue
		}
		for _, p := range c.RequiresPermissions {
			if !slices.Contains(m.Permissions, p) {
				add("cap-perm", "requires %s, whose contract needs %s, but permissions does not declare it", q.Capability, p)
			}
		}
		if mode == ModeRegistry && cat != nil && !q.Optional {
			if _, verified, ok := cat.DefaultProvider(r.Key()); !ok || !verified {
				add("cap-default-verified", "%s has no verified default provider in the catalog", r.Key())
			}
		}
	}
	return fs
}

func drift(cat capability.Catalog, c capability.Contract) string {
	if _, hash, ok := cat.Contract(c.Capability, c.Minor); ok {
		if hash != c.Hash() {
			return fmt.Sprintf("minor %d differs from the catalog's", c.Minor)
		}
		return ""
	}
	for minor := c.Minor - 1; minor >= 0; minor-- {
		if older, _, ok := cat.Contract(c.Capability, minor); ok {
			if err := capability.Compatible(older, c); err != nil {
				return fmt.Sprintf("not compatible with catalog minor %d: %v", minor, err)
			}
			return ""
		}
	}
	return ""
}
