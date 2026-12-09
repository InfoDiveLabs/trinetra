package lint

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strconv"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// Options carries what the capability rules compare a plugin against.
type Options struct{ Catalog capability.Catalog }

type capUse struct {
	kind        string
	ref, method string
	at          string
	dynRef      bool
	dynMethod   bool
}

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

func resolveRequired(m manifest.Manifest, own map[string]capability.Contract, cat capability.Catalog) map[string]capability.Contract {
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

func strLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(bl.Value)
	return v, err == nil
}

func (s *scan) capCall(name string, c *ast.CallExpr) {
	refAt, methAt := 0, -1
	switch name {
	case "Serve":
		methAt = 1
	case "Call":
		refAt, methAt = 1, 2
	}
	u := capUse{kind: name, at: s.at(c)}
	var ok bool
	if u.ref, ok = strLit(c.Args[refAt]); !ok {
		u.dynRef = true
	}
	if methAt >= 0 {
		if u.method, ok = strLit(c.Args[methAt]); !ok {
			u.dynMethod = true
		}
	}
	s.uses = append(s.uses, u)
}

// capSource checks the SDK capability calls found in the source against the manifest and contracts.
func (s *scan) capSource(m manifest.Manifest, own map[string]capability.Contract, cat capability.Catalog) {
	add := func(rule string, warn bool, format string, a ...any) {
		s.out = append(s.out, Finding{Rule: rule, Warn: warn, Msg: fmt.Sprintf(format, a...)})
	}
	required := resolveRequired(m, own, cat)
	reqKeys := map[string]bool{}
	for _, q := range m.Requires {
		if r, err := manifest.ParseCapRef(q.Capability); err == nil {
			reqKeys[r.Key()] = true
		}
	}
	served := map[string]map[string]bool{}
	dynServe := map[string]bool{}
	used := map[string]bool{}
	dynUse := false
	for _, u := range s.uses {
		if u.dynRef || u.dynMethod {
			add("cap-dynamic", true, "%s: %s needs a string literal reference and method to be checked", u.at, u.kind)
		}
		if u.dynRef {
			dynServe[""] = dynServe[""] || u.kind == "Serve"
			dynUse = dynUse || u.kind != "Serve"
			continue
		}
		r, err := manifest.ParseCapRef(u.ref)
		if err != nil {
			add("cap-unknown", false, "%s: %q is not a capability reference", u.at, u.ref)
			continue
		}
		key := r.Key()
		if u.kind == "Serve" {
			if !slices.Contains(m.Provides, key) {
				add("cap-unknown", false, "%s: Serve %s, which this plugin does not provide", u.at, key)
				continue
			}
			if u.dynMethod {
				dynServe[key] = true
				continue
			}
			if c, ok := own[key]; ok {
				if _, ok := c.Method(u.method); !ok {
					add("cap-unknown", false, "%s: %s has no method %q", u.at, key, u.method)
					continue
				}
			}
			if served[key] == nil {
				served[key] = map[string]bool{}
			}
			served[key][u.method] = true
			continue
		}
		if !reqKeys[key] {
			add("cap-unknown", false, "%s: %s is not declared in requires", u.at, key)
			continue
		}
		used[key] = true
		if c, ok := required[key]; ok && u.kind == "Call" && !u.dynMethod {
			if _, ok := c.Method(u.method); !ok {
				add("cap-unknown", false, "%s: %s has no method %q at the required minor", u.at, key, u.method)
			}
		}
	}
	if !dynServe[""] {
		for _, p := range m.Provides {
			c, ok := own[p]
			if !ok || dynServe[p] {
				continue
			}
			for _, sv := range c.Services {
				if !served[p][sv.Method] {
					add("cap-unserved", false, "%s declares method %q but the source never serves it", p, sv.Method)
				}
			}
		}
	}
	if !dynUse {
		for _, q := range m.Requires {
			if r, err := manifest.ParseCapRef(q.Capability); err == nil && !used[r.Key()] {
				add("cap-unused", true, "%s is required but no code uses it", q.Capability)
			}
		}
	}
}
