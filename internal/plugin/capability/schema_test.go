package capability

import (
	"encoding/json"
	"strings"
	"testing"
)

func parseSchema(t *testing.T, s string) *Schema {
	t.Helper()
	var sc Schema
	if err := json.Unmarshal([]byte(s), &sc); err != nil {
		t.Fatal(err)
	}
	if err := sc.check(1); err != nil {
		t.Fatalf("schema invalid: %v", err)
	}
	return &sc
}

func TestSchemaValidate(t *testing.T) {
	s := parseSchema(t, `{"type":"object","additionalProperties":false,"required":["items"],"properties":{
	  "items":{"type":"array","maxItems":2,"items":{"type":"object","required":["n"],"properties":{
	    "n":{"type":"integer"},"s":{"type":"string","maxLength":3,"enum":["a","bb","ccc"]},"x":{"type":"number"},"b":{"type":"boolean"}}}}}}`)
	ok := []string{`{"items":[]}`, `{"items":[{"n":1},{"n":-2,"s":"a","x":1.5e3,"b":true}]}`}
	for _, in := range ok {
		if err := s.Validate(json.RawMessage(in)); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
	bad := map[string]string{
		"extra key":       `{"items":[],"z":1}`,
		"missing":         `{}`,
		"maxItems":        `{"items":[{"n":1},{"n":1},{"n":1}]}`,
		"wrong type":      `{"items":{}}`,
		"nested required": `{"items":[{}]}`,
		"integer frac":    `{"items":[{"n":1.5}]}`,
		"integer exp":     `{"items":[{"n":1e2}]}`,
		"enum":            `{"items":[{"n":1,"s":"zz"}]}`,
		"maxLength":       `{"items":[{"n":1,"s":"dddd"}]}`,
		"string as num":   `{"items":[{"n":"1"}]}`,
		"null":            `null`,
		"duplicate key":   `{"items":[],"items":[]}`,
		"nested dup key":  `{"items":[{"n":1,"n":2}]}`,
		"trailing":        `{"items":[]} {}`,
		"not json":        `{`,
		"empty":           ``,
	}
	for name, in := range bad {
		if err := s.Validate(json.RawMessage(in)); err == nil {
			t.Errorf("%s: accepted %s", name, in)
		}
	}
}

func TestSchemaValidateMaxLengthCountsRunes(t *testing.T) {
	s := parseSchema(t, `{"type":"string","maxLength":2}`)
	if err := s.Validate(json.RawMessage(`"éé"`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(json.RawMessage(`"ééé"`)); err == nil {
		t.Fatal("accepted")
	}
}

func TestSchemaValidateRefusesDeepInput(t *testing.T) {
	s := parseSchema(t, `{"type":"object"}`)
	in := strings.Repeat(`{"a":`, 200) + `1` + strings.Repeat(`}`, 200)
	if err := s.Validate(json.RawMessage(in)); err == nil {
		t.Fatal("deep input accepted")
	}
}

func TestNilSchemaFailsClosed(t *testing.T) {
	var s *Schema
	if err := s.Validate(json.RawMessage(`{}`)); err == nil {
		t.Fatal("nil schema accepted input")
	}
}

func nested(depth int) string {
	if depth == 1 {
		return `{"type":"string"}`
	}
	return `{"type":"object","properties":{"a":` + nested(depth-1) + `}}`
}

func contractWithSchema(sc string) string {
	return `{"capability":"deep@1","minor":0,"title":"Deep","services":[{"method":"m","request":` + sc + `,"response":{"type":"object"}}]}`
}

func TestSchemaDepthLimitAtParse(t *testing.T) {
	if _, err := ParseContract([]byte(contractWithSchema(nested(MaxSchemaDepth)))); err != nil {
		t.Fatalf("depth %d: %v", MaxSchemaDepth, err)
	}
	if _, err := ParseContract([]byte(contractWithSchema(nested(MaxSchemaDepth + 1)))); err == nil {
		t.Fatal("depth 7 accepted")
	}
}

func TestSchemaParseRejects(t *testing.T) {
	rows := map[string]string{
		"no type":          `{}`,
		"unknown type":     `{"type":"null"}`,
		"unknown field":    `{"type":"object","pattern":"x"}`,
		"props on string":  `{"type":"string","properties":{}}`,
		"items on object":  `{"type":"object","items":{"type":"string"}}`,
		"array no items":   `{"type":"array"}`,
		"enum on number":   `{"type":"number","enum":["a"]}`,
		"maxLength on arr": `{"type":"array","items":{"type":"string"},"maxLength":1}`,
		"negative max":     `{"type":"string","maxLength":-1}`,
		"huge max":         `{"type":"array","items":{"type":"string"},"maxItems":99999999}`,
		"required unknown": `{"type":"object","required":["x"],"properties":{"y":{"type":"string"}}}`,
		"dup required":     `{"type":"object","required":["x","x"],"properties":{"x":{"type":"string"}}}`,
		"null property":    `{"type":"object","properties":{"x":null}}`,
		"bad prop name":    `{"type":"object","properties":{"X y":{"type":"string"}}}`,
		"dup enum":         `{"type":"string","enum":["a","a"]}`,
	}
	for name, sc := range rows {
		if _, err := ParseContract([]byte(contractWithSchema(sc))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSchemaRefusesCaseFoldedKeys(t *testing.T) {
	s := parseSchema(t, `{"type":"object","properties":{"state":{"type":"string","enum":["up","down"]}}}`)
	for _, in := range []string{`{"state":"up","State":"x"}`, `{"State":"x"}`, `{"STATE":"up"}`} {
		if err := s.Validate(json.RawMessage(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	open := parseSchema(t, `{"type":"object"}`)
	if err := open.Validate(json.RawMessage(`{"a":1,"A":2}`)); err == nil {
		t.Error("fold-equal siblings accepted")
	}
	if err := open.Validate(json.RawMessage(`{"a":1,"b":2}`)); err != nil {
		t.Error(err)
	}
}

func TestSchemaValidateNilGuards(t *testing.T) {
	for _, s := range []*Schema{
		{Type: "array"},
		{Type: "object", Properties: map[string]*Schema{"a": nil}},
	} {
		in := json.RawMessage(`[1]`)
		if s.Type == "object" {
			in = json.RawMessage(`{"a":1}`)
		}
		if err := s.Validate(in); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
}

func TestSchemaNumberRange(t *testing.T) {
	s := parseSchema(t, `{"type":"number"}`)
	if err := s.Validate(json.RawMessage(`1e999`)); err == nil {
		t.Fatal("1e999 accepted")
	}
	if err := s.Validate(json.RawMessage(`1.5e3`)); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaErrorsTruncatePayload(t *testing.T) {
	long := strings.Repeat("k", 500)
	s := parseSchema(t, `{"type":"object","additionalProperties":false,"properties":{"e":{"type":"string","enum":["a"]}}}`)
	for _, in := range []string{`{"` + long + `":1}`, `{"e":"` + long + `"}`, `{"a":1,"a":2,"` + long + `":1}`, `{"` + long + `":1,"` + long + `":2}`} {
		err := s.Validate(json.RawMessage(in))
		if err == nil || len(err.Error()) > 200 {
			t.Errorf("%.40s: %v", in, err)
		}
	}
}
