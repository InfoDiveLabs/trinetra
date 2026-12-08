package fakeproxmox

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed testdata/schema.json
var schemaJSON []byte

type endpoint struct {
	Parameters  map[string]any `json:"parameters"`
	Returns     map[string]any `json:"returns"`
	Permissions map[string]any `json:"permissions"`
}

var (
	schemaOnce sync.Once
	schemas    map[string]map[string]endpoint
	patterns   sync.Map
)

func loadSchema() map[string]map[string]endpoint {
	schemaOnce.Do(func() {
		if err := json.Unmarshal(schemaJSON, &schemas); err != nil {
			panic("fakeproxmox: bad embedded schema: " + err.Error())
		}
	})
	return schemas
}

func lookup(product, path string) (endpoint, bool) {
	e, ok := loadSchema()[product][path]
	return e, ok
}

func compile(p string) *regexp.Regexp {
	if re, ok := patterns.Load(p); ok {
		return re.(*regexp.Regexp)
	}
	src := strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/")
	re := regexp.MustCompile(src)
	patterns.Store(p, re)
	return re
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func isFalse(v any) bool {
	switch x := v.(type) {
	case bool:
		return !x
	case float64:
		return x == 0
	}
	return false
}

func isOptional(s map[string]any) bool {
	switch x := s["optional"].(type) {
	case bool:
		return x
	case float64:
		return x != 0
	}
	return false
}

// flatten merges allOf members into one object schema.
func flatten(s map[string]any) map[string]any {
	if _, ok := s["allOf"].([]any); !ok {
		return s
	}
	out := map[string]any{"type": "object"}
	props := map[string]any{}
	strict := false
	var add func(m map[string]any)
	add = func(m map[string]any) {
		if sub, ok := m["allOf"].([]any); ok {
			for _, p := range sub {
				add(asMap(p))
			}
		}
		for k, v := range asMap(m["properties"]) {
			props[k] = v
		}
		if isFalse(m["additionalProperties"]) {
			strict = true
		}
	}
	add(s)
	out["properties"] = props
	if strict {
		out["additionalProperties"] = false
	}
	return out
}

func checkValue(s map[string]any, v any, path string, errs *[]string) {
	s = flatten(s)
	bad := func(format string, a ...any) { *errs = append(*errs, path+": "+fmt.Sprintf(format, a...)) }
	if en, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range en {
			if e == v {
				found = true
			}
		}
		if !found {
			bad("%v not in enum %v", v, en)
			return
		}
	}
	switch s["type"] {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			bad("want object, got %T", v)
			return
		}
		props := asMap(s["properties"])
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps := asMap(props[k])
			val, present := m[k]
			if !present {
				if !isOptional(ps) {
					bad("missing required field %q", k)
				}
				continue
			}
			checkValue(ps, val, path+"."+k, errs)
		}
		if isFalse(s["additionalProperties"]) {
			for k := range m {
				if _, ok := props[k]; !ok {
					bad("field %q not in schema", k)
				}
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			bad("want array, got %T", v)
			return
		}
		if it := asMap(s["items"]); it != nil {
			for i, e := range a {
				checkValue(it, e, fmt.Sprintf("%s[%d]", path, i), errs)
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			bad("want string, got %T (%v)", v, v)
			return
		}
		if n, ok := s["minLength"].(float64); ok && float64(len(str)) < n {
			bad("%q shorter than %v", str, n)
		}
		if n, ok := s["maxLength"].(float64); ok && float64(len(str)) > n {
			bad("%q longer than %v", str, n)
		}
		if p, ok := s["pattern"].(string); ok && !compile(p).MatchString(str) {
			bad("%q does not match %s", str, p)
		}
	case "integer", "number":
		f, ok := v.(float64)
		if !ok {
			bad("want %v, got %T (%v)", s["type"], v, v)
			return
		}
		if s["type"] == "integer" && f != float64(int64(f)) {
			bad("%v is not an integer", f)
		}
		if n, ok := s["minimum"].(float64); ok && f < n {
			bad("%v below minimum %v", f, n)
		}
		if n, ok := s["maximum"].(float64); ok && f > n {
			bad("%v above maximum %v", f, n)
		}
	case "boolean":
		// PVE documents booleans but serialises many of them as 0/1.
		switch x := v.(type) {
		case bool:
		case float64:
			if x != 0 && x != 1 {
				bad("boolean as number must be 0 or 1, got %v", x)
			}
		default:
			bad("want boolean, got %T", v)
		}
	}
}

// ValidateResponse checks a decoded response "data" member against the schema's returns for product ("pve" or "pbs") at path.
func ValidateResponse(product, path string, data any) []string {
	e, ok := lookup(product, path)
	if !ok {
		return []string{"no schema for " + product + " " + path}
	}
	var errs []string
	checkValue(e.Returns, data, "data", &errs)
	return errs
}

var boolWords = map[string]bool{"1": true, "0": true, "true": true, "false": true, "yes": true, "no": true, "on": true, "off": true}

// checkParams validates query parameters against the schema; path parameters are excluded from the query vocabulary.
func checkParams(product, path string, q url.Values, pathParams map[string]string) []string {
	e, ok := lookup(product, path)
	if !ok {
		return []string{"no schema for " + path}
	}
	props := asMap(e.Parameters["properties"])
	var errs []string
	for k, vals := range q {
		ps := asMap(props[k])
		if ps == nil {
			errs = append(errs, fmt.Sprintf("%s: property is not defined in schema and the schema does not allow additional properties", k))
			continue
		}
		if _, isPath := pathParams[k]; isPath {
			errs = append(errs, k+": path parameter given in the query")
			continue
		}
		for _, val := range vals {
			if msg := checkParam(ps, val); msg != "" {
				errs = append(errs, k+": "+msg)
			}
		}
	}
	for k, ps := range props {
		if isOptional(asMap(ps)) {
			continue
		}
		if _, isPath := pathParams[k]; isPath {
			if msg := checkParam(asMap(ps), pathParams[k]); msg != "" {
				errs = append(errs, k+": "+msg)
			}
			continue
		}
		if _, given := q[k]; !given {
			errs = append(errs, k+": property is missing and it is not optional")
		}
	}
	sort.Strings(errs)
	return errs
}

func checkParam(ps map[string]any, val string) string {
	if ps["type"] == "array" {
		return checkParam(asMap(ps["items"]), val)
	}
	switch ps["type"] {
	case "integer":
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return "value '" + val + "' is not a valid integer"
		}
		if m, ok := ps["minimum"].(float64); ok && float64(n) < m {
			return "value must have a minimum value of " + strconv.FormatFloat(m, 'f', -1, 64)
		}
	case "boolean":
		if !boolWords[strings.ToLower(val)] {
			return "type check ('boolean') failed - got '" + val + "'"
		}
	case "string":
		if en, ok := ps["enum"].([]any); ok {
			found := false
			for _, e := range en {
				if e == val {
					found = true
				}
			}
			if !found {
				return "value '" + val + "' does not have a value in the enumeration"
			}
		}
		if p, ok := ps["pattern"].(string); ok && !compile(p).MatchString(val) {
			return "value '" + val + "' does not match the pattern"
		}
		if n, ok := ps["maxLength"].(float64); ok && float64(len(val)) > n {
			return "value may only be " + strconv.FormatFloat(n, 'f', -1, 64) + " characters long"
		}
		if n, ok := ps["minLength"].(float64); ok && float64(len(val)) < n {
			return "value must be at least " + strconv.FormatFloat(n, 'f', -1, 64) + " characters long"
		}
	}
	return ""
}

func parseBool(s string) bool {
	switch strings.ToLower(s) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
