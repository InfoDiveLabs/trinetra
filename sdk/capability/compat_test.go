package capability

import (
	"strings"
	"testing"
)

func TestCompatible(t *testing.T) {
	older := mustParse(t, checksV1)
	grow := func(mut func(s string) string) Contract {
		s := strings.Replace(checksV1, `"minor": 2`, `"minor": 3`, 1)
		return mustParse(t, mut(s))
	}

	ok := grow(func(s string) string {
		s = strings.Replace(s, `"services": [`, `"services": [
    {"method": "stats", "since": 3, "request": {"type":"object"}, "response": {"type":"object"}},`, 1)
		s = strings.Replace(s, `"series": [`, `"series": [
    {"pattern": "check.<name>.code", "unit": "", "since": 3},`, 1)
		return strings.Replace(s, `"state": {"type": "string", "enum": ["up", "down"]}`, `"state": {"type": "string", "enum": ["up"]}, "extra": {"type":"string"}`, 1)
	})
	if err := Compatible(older, ok); err != nil {
		t.Fatalf("additive change refused: %v", err)
	}

	bad := map[string]Contract{
		"same minor": older,
		"added no since": grow(func(s string) string {
			return strings.Replace(s, `"series": [`, `"series": [{"pattern":"check.<name>.x","unit":"","since":2},`, 1)
		}),
		"removed series": grow(func(s string) string {
			return strings.Replace(s, `{"pattern": "check.<name>.latency_ms", "unit": "ms", "since": 1}`, `{"pattern": "check.<name>.zzz", "unit": "ms", "since": 3}`, 1)
		}),
		"retyped unit": grow(func(s string) string { return strings.Replace(s, `"unit": "ms"`, `"unit": "s"`, 1) }),
		"retyped response": grow(func(s string) string {
			return strings.Replace(s, `"name": {"type": "string", "maxLength": 64}`, `"name": {"type": "integer"}`, 1)
		}),
		"removed response": grow(func(s string) string {
			s = strings.Replace(s, `"items": {"type": "object", "required": ["name"], "properties": {`, `"items": {"type": "object", "properties": {`, 1)
			return strings.Replace(s, `"name": {"type": "string", "maxLength": 64},`, ``, 1)
		}),
		"new required req": grow(func(s string) string {
			return strings.Replace(s, `"required": ["name"], "properties": {"name": {"type": "string"}}`, `"required": ["name","x"], "properties": {"name": {"type": "string"}, "x": {"type":"string"}}`, 1)
		}),
		"removed method":            grow(func(s string) string { return strings.Replace(s, `"method": "run"`, `"method": "run2", "since": 3`, 1) }),
		"response required dropped": grow(func(s string) string { return strings.Replace(s, `"required": ["checks"], `, ``, 1) }),
		"response enum grew": grow(func(s string) string {
			return strings.Replace(s, `"enum": ["up", "down"]`, `"enum": ["up", "down", "sideways"]`, 1)
		}),
		"request forbids extra": grow(func(s string) string {
			return strings.Replace(s, `"request": {"type": "object", "required": ["name"]`, `"request": {"type": "object", "additionalProperties": false, "required": ["name"]`, 1)
		}),
		"method perm added": grow(func(s string) string {
			return strings.Replace(s, `"requires_permissions": ["net.outbound"]`, `"requires_permissions": ["net.outbound","net.listen"]`, 1)
		}),
		"contract perm added": grow(func(s string) string {
			return strings.Replace(s, `"requires_permissions": ["metrics.read"]`, `"requires_permissions": ["metrics.read","docker.read"]`, 1)
		}),
		"other capability": grow(func(s string) string { return strings.Replace(s, `"checks@1"`, `"checks@2"`, 1) }),
	}
	for name, n := range bad {
		if err := Compatible(older, n); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCompatibleRequestDirections(t *testing.T) {
	mk := func(minor int, req string) Contract {
		return mustParse(t, `{"capability":"c1@1","minor":`+string(rune('0'+minor))+`,"title":"C","services":[{"method":"m","since":0,"request":`+req+`,"response":{"type":"object"}}]}`)
	}
	a := mk(0, `{"type":"object","properties":{"q":{"type":"string","maxLength":10}}}`)
	if err := Compatible(a, mk(1, `{"type":"object","properties":{"q":{"type":"string","maxLength":20},"r":{"type":"string"}}}`)); err != nil {
		t.Fatalf("widening request refused: %v", err)
	}
	if err := Compatible(a, mk(1, `{"type":"object","properties":{"q":{"type":"string","maxLength":5}}}`)); err == nil {
		t.Fatal("narrowing request accepted")
	}
	if err := Compatible(a, mk(1, `{"type":"object","properties":{"q":{"type":"string"}}}`)); err != nil {
		t.Fatalf("dropping a request limit refused: %v", err)
	}
}
