package capability

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	// MaxSchemaDepth bounds how deeply a contract schema may nest.
	MaxSchemaDepth = 6

	maxInputDepth   = 32
	maxSchemaFanout = 64
	maxSchemaLimit  = 1 << 16
	maxEnumRunes    = 128
)

var integerPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// Schema is the small structural subset of JSON Schema that contracts use.
type Schema struct {
	Type                 string             `json:"type"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Required             []string           `json:"required,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	Enum                 []string           `json:"enum,omitempty"`
	AdditionalProperties *bool              `json:"additionalProperties,omitempty"`
	MaxItems             *int               `json:"maxItems,omitempty"`
	MaxLength            *int               `json:"maxLength,omitempty"`
}

func (s *Schema) allowsExtra() bool { return s.AdditionalProperties == nil || *s.AdditionalProperties }

// check validates the schema itself; depth is 1 at the root.
func (s *Schema) check(depth int) error {
	if s == nil {
		return errors.New("schema is null")
	}
	if depth > MaxSchemaDepth {
		return fmt.Errorf("schema nests deeper than %d levels", MaxSchemaDepth)
	}
	switch s.Type {
	case "object", "array", "string", "number", "integer", "boolean":
	default:
		return fmt.Errorf("schema type %q is not supported", s.Type)
	}
	isObj, isArr, isStr := s.Type == "object", s.Type == "array", s.Type == "string"
	if (!isObj && (s.Properties != nil || s.Required != nil || s.AdditionalProperties != nil)) ||
		(!isArr && (s.Items != nil || s.MaxItems != nil)) ||
		(!isStr && (s.Enum != nil || s.MaxLength != nil)) {
		return fmt.Errorf("schema of type %s carries fields that do not apply to it", s.Type)
	}
	if len(s.Properties) > maxSchemaFanout || len(s.Required) > maxSchemaFanout || len(s.Enum) > maxSchemaFanout {
		return fmt.Errorf("schema lists more than %d entries", maxSchemaFanout)
	}
	for k, p := range s.Properties {
		if !manifest.KeyPattern.MatchString(k) {
			return fmt.Errorf("property name %q is invalid", k)
		}
		if err := p.check(depth + 1); err != nil {
			return fmt.Errorf("property %s: %w", k, err)
		}
	}
	seen := map[string]bool{}
	for _, r := range s.Required {
		if _, ok := s.Properties[r]; !ok {
			return fmt.Errorf("required property %q is not declared", r)
		}
		if seen[r] {
			return fmt.Errorf("required property %q is listed twice", r)
		}
		seen[r] = true
	}
	if isArr {
		if s.Items == nil {
			return errors.New("array schema needs items")
		}
		if err := s.Items.check(depth + 1); err != nil {
			return fmt.Errorf("items: %w", err)
		}
	}
	seen = map[string]bool{}
	for _, e := range s.Enum {
		if !runesIn(e, 1, maxEnumRunes) || seen[e] {
			return fmt.Errorf("enum value %q is empty, too long or repeated", e)
		}
		seen[e] = true
	}
	for _, n := range []*int{s.MaxItems, s.MaxLength} {
		if n != nil && (*n < 0 || *n > maxSchemaLimit) {
			return fmt.Errorf("limit %d is outside 0-%d", *n, maxSchemaLimit)
		}
	}
	return nil
}

// clip shortens payload-derived text for error messages.
func clip(s string) string {
	if len(s) <= 64 {
		return s
	}
	return strings.ToValidUTF8(s[:64], "") + "…"
}

func foldKey(k string) string { return strings.ToLower(strings.ToUpper(k)) }

func runesIn(s string, lo, hi int) bool {
	n := utf8.RuneCountInString(s)
	return n >= lo && n <= hi
}

// Validate checks raw against the schema; a nil schema accepts nothing.
func (s *Schema) Validate(raw json.RawMessage) error {
	if s == nil {
		return errors.New("no schema to validate against")
	}
	if len(raw) > protocol.MaxCapPayload {
		return fmt.Errorf("payload larger than %d bytes", protocol.MaxCapPayload)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := readValue(dec, 0)
	if err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON value")
	}
	return s.validate(v, "$")
}

// readValue decodes one JSON value, refusing duplicate object keys and excess nesting.
func readValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxInputDepth {
		return nil, fmt.Errorf("JSON nests deeper than %d levels", maxInputDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if d == '[' {
		arr := []any{}
		for dec.More() {
			v, err := readValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return arr, nil
	}
	obj := map[string]any{}
	folded := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		key, _ := kt.(string)
		if _, dup := obj[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", clip(key))
		}
		if folded[foldKey(key)] {
			return nil, fmt.Errorf("key %q repeats another key in different letter case", clip(key))
		}
		folded[foldKey(key)] = true
		v, err := readValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		obj[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return obj, nil
}

func (s *Schema) validate(v any, path string) error {
	if s == nil {
		return fmt.Errorf("%s: no schema", path)
	}
	switch s.Type {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object", path)
		}
		for _, r := range s.Required {
			if _, ok := obj[r]; !ok {
				return fmt.Errorf("%s: missing required property %q", path, r)
			}
		}
		for k, val := range obj {
			sub, declared := s.Properties[k]
			if !declared {
				for d := range s.Properties {
					if strings.EqualFold(d, k) {
						return fmt.Errorf("%s: property %q differs from %q only in letter case", path, clip(k), d)
					}
				}
				if !s.allowsExtra() {
					return fmt.Errorf("%s: unexpected property %q", path, clip(k))
				}
				continue
			}
			if err := sub.validate(val, path+"."+k); err != nil {
				return err
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: want an array", path)
		}
		if s.Items == nil {
			return fmt.Errorf("%s: array schema has no items", path)
		}
		if s.MaxItems != nil && len(arr) > *s.MaxItems {
			return fmt.Errorf("%s: more than %d items", path, *s.MaxItems)
		}
		for i, e := range arr {
			if err := s.Items.validate(e, path+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: want a string", path)
		}
		if s.MaxLength != nil && utf8.RuneCountInString(str) > *s.MaxLength {
			return fmt.Errorf("%s: longer than %d characters", path, *s.MaxLength)
		}
		if len(s.Enum) > 0 && !slices.Contains(s.Enum, str) {
			return fmt.Errorf("%s: %q is not an allowed value", path, clip(str))
		}
	case "number":
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s: want a number", path)
		}
		if _, err := strconv.ParseFloat(n.String(), 64); err != nil {
			return fmt.Errorf("%s: number out of range", path)
		}
	case "integer":
		n, ok := v.(json.Number)
		if !ok || !integerPattern.MatchString(n.String()) {
			return fmt.Errorf("%s: want an integer", path)
		}
		if _, err := strconv.ParseInt(n.String(), 10, 64); err != nil {
			return fmt.Errorf("%s: integer out of range", path)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: want a boolean", path)
		}
	}
	return nil
}
