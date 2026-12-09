package srclint

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strconv"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

type capUse struct {
	kind        string
	ref, method string
	at          string
	dynRef      bool
	dynMethod   bool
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
		s.out = append(s.out, plugincheck.Finding{Rule: rule, Warn: warn, Msg: fmt.Sprintf(format, a...)})
	}
	required := plugincheck.ResolveRequired(m, own, cat)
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
