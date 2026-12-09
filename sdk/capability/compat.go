package capability

import (
	"errors"
	"fmt"
	"slices"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// Compatible reports why newer cannot replace older (a response object with additionalProperties:false is frozen for the whole major version): it must be the same capability at a higher minor, remove or retype nothing, add no required request field, and mark every addition with a since above older.Minor.
func Compatible(older, newer Contract) error {
	if older.Capability != newer.Capability {
		return fmt.Errorf("capability changed from %s to %s", older.Capability, newer.Capability)
	}
	if newer.Minor <= older.Minor {
		return fmt.Errorf("minor %d is not above %d", newer.Minor, older.Minor)
	}
	if !samePerms(older.RequiresPermissions, newer.RequiresPermissions) {
		return errors.New("contract-level requires_permissions changed")
	}
	newSeries := map[string]SeriesDecl{}
	for _, s := range newer.Series {
		newSeries[s.Pattern] = s
	}
	oldSeries := map[string]bool{}
	for _, o := range older.Series {
		oldSeries[o.Pattern] = true
		n, ok := newSeries[o.Pattern]
		switch {
		case !ok:
			return fmt.Errorf("series %q was removed", o.Pattern)
		case n.Unit != o.Unit:
			return fmt.Errorf("series %q changed unit from %q to %q", o.Pattern, o.Unit, n.Unit)
		case n.Since != o.Since:
			return fmt.Errorf("series %q changed since", o.Pattern)
		}
	}
	for _, n := range newer.Series {
		if !oldSeries[n.Pattern] && n.Since <= older.Minor {
			return fmt.Errorf("new series %q needs since above %d", n.Pattern, older.Minor)
		}
	}
	oldMethods := map[string]bool{}
	for _, o := range older.Services {
		oldMethods[o.Method] = true
		n, ok := newer.Method(o.Method)
		if !ok {
			return fmt.Errorf("method %q was removed", o.Method)
		}
		if n.Since != o.Since {
			return fmt.Errorf("method %q changed since", o.Method)
		}
		for _, p := range n.RequiresPermissions {
			if !slices.Contains(o.RequiresPermissions, p) {
				return fmt.Errorf("method %q now requires %s", o.Method, p)
			}
		}
		if err := schemaCompat(o.Request, n.Request, true, "request"); err != nil {
			return fmt.Errorf("method %q: %w", o.Method, err)
		}
		if err := schemaCompat(o.Response, n.Response, false, "response"); err != nil {
			return fmt.Errorf("method %q: %w", o.Method, err)
		}
	}
	for _, n := range newer.Services {
		if !oldMethods[n.Method] && n.Since <= older.Minor {
			return fmt.Errorf("new method %q needs since above %d", n.Method, older.Minor)
		}
	}
	return nil
}

func samePerms(a, b []manifest.Permission) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(p manifest.Permission) bool { return !slices.Contains(b, p) })
}

// limitOK checks a numeric bound: a request may only loosen it, a response only tighten it.
func limitOK(o, n *int, request bool) bool {
	if request {
		return n == nil || (o != nil && *n >= *o)
	}
	return o == nil || (n != nil && *n <= *o)
}

func schemaCompat(o, n *Schema, request bool, path string) error {
	if o == nil || n == nil {
		if o != n {
			return fmt.Errorf("%s: schema added or removed", path)
		}
		return nil
	}
	if o.Type != n.Type {
		return fmt.Errorf("%s: type changed from %s to %s", path, o.Type, n.Type)
	}
	switch o.Type {
	case "object":
		for k, op := range o.Properties {
			np, ok := n.Properties[k]
			if !ok {
				return fmt.Errorf("%s: property %q was removed", path, k)
			}
			if err := schemaCompat(op, np, request, path+"."+k); err != nil {
				return err
			}
		}
		if request {
			for _, r := range n.Required {
				if !slices.Contains(o.Required, r) {
					return fmt.Errorf("%s: %q became required", path, r)
				}
			}
			if o.allowsExtra() && !n.allowsExtra() {
				return fmt.Errorf("%s: now rejects unknown properties", path)
			}
			break
		}
		for _, r := range o.Required {
			if !slices.Contains(n.Required, r) {
				return fmt.Errorf("%s: %q is no longer required", path, r)
			}
		}
		if !o.allowsExtra() && (n.allowsExtra() || len(n.Properties) > len(o.Properties)) {
			return fmt.Errorf("%s: closed object gained properties", path)
		}
	case "array":
		if !limitOK(o.MaxItems, n.MaxItems, request) {
			return fmt.Errorf("%s: maxItems moved the wrong way", path)
		}
		return schemaCompat(o.Items, n.Items, request, path+"[]")
	case "string":
		if !limitOK(o.MaxLength, n.MaxLength, request) {
			return fmt.Errorf("%s: maxLength moved the wrong way", path)
		}
		if err := enumCompat(o.Enum, n.Enum, request); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func enumCompat(o, n []string, request bool) error {
	switch {
	case request && len(o) == 0 && len(n) > 0:
		return errors.New("request gained an enum")
	case request && len(o) > 0 && len(n) > 0 && slices.ContainsFunc(o, func(v string) bool { return !slices.Contains(n, v) }):
		return errors.New("request enum lost a value")
	case !request && len(o) > 0 && (len(n) == 0 || slices.ContainsFunc(n, func(v string) bool { return !slices.Contains(o, v) })):
		return errors.New("response enum gained a value")
	}
	return nil
}
