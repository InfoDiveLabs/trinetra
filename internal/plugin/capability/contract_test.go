package capability

import (
	"strings"
	"testing"
)

const checksV1 = `{
  "capability": "checks@1",
  "minor": 2,
  "title": "Checks",
  "description": "Uptime checks",
  "requires_permissions": ["metrics.read"],
  "series": [
    {"pattern": "check.<name>.up", "unit": "bool", "description": "up", "since": 0},
    {"pattern": "check.<name>.latency_ms", "unit": "ms", "since": 1}
  ],
  "services": [
    {"method": "list", "since": 0,
     "request": {"type": "object", "additionalProperties": false},
     "response": {"type": "object", "required": ["checks"], "properties": {
        "checks": {"type": "array", "maxItems": 100, "items": {"type": "object", "required": ["name"], "properties": {
          "name": {"type": "string", "maxLength": 64},
          "state": {"type": "string", "enum": ["up", "down"]}}}}}}},
    {"method": "run", "since": 2, "requires_permissions": ["net.outbound"],
     "request": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}},
     "response": {"type": "object", "properties": {"ok": {"type": "boolean"}}}}
  ]
}`

func mustParse(t *testing.T, s string) Contract {
	t.Helper()
	c, err := ParseContract([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseContractValid(t *testing.T) {
	c := mustParse(t, checksV1)
	if c.Capability != "checks@1" || c.Minor != 2 || len(c.Series) != 2 || len(c.Services) != 2 {
		t.Fatalf("%+v", c)
	}
	if m, ok := c.Method("run"); !ok || m.Since != 2 {
		t.Fatal("Method")
	}
	if _, ok := c.Method("nope"); ok {
		t.Fatal("Method found a ghost")
	}
}

func replace(t *testing.T, old, new string) string {
	t.Helper()
	if !strings.Contains(checksV1, old) {
		t.Fatalf("fixture lacks %q", old)
	}
	return strings.Replace(checksV1, old, new, 1)
}

func TestParseContractRejectsActionPermissionAtTop(t *testing.T) {
	_, err := ParseContract([]byte(replace(t, `["metrics.read"]`, `["net.outbound"]`)))
	if err == nil || !strings.Contains(err.Error(), "requires_permissions") {
		t.Fatalf("%v", err)
	}
}

func TestParseContractAllowsActionPermissionOnMethod(t *testing.T) {
	mustParse(t, checksV1)
}

func TestParseContractRejectsDefaultProvider(t *testing.T) {
	if _, err := ParseContract([]byte(replace(t, `"minor": 2,`, `"minor": 2, "default_provider": "x",`))); err == nil {
		t.Fatal("accepted")
	}
}

func TestParseContractRejectsSinceAboveMinor(t *testing.T) {
	if _, err := ParseContract([]byte(replace(t, `"since": 1}`, `"since": 3}`))); err == nil {
		t.Fatal("accepted")
	}
}

func TestParseContractRejects(t *testing.T) {
	rows := map[string]string{
		"minor in capability": replace(t, `"checks@1"`, `"checks@1.0"`),
		"bad capability":      replace(t, `"checks@1"`, `"Checks"`),
		"no <name>":           replace(t, `check.<name>.up`, `check.up`),
		"two <name>":          replace(t, `check.<name>.up`, `<name>.<name>`),
		"bad fixed char":      replace(t, `check.<name>.up`, `Check.<name>.up`),
		"star in pattern":     replace(t, `check.<name>.up`, `check.*.<name>`),
		"duplicate pattern":   replace(t, `check.<name>.latency_ms`, `check.<name>.up`),
		"duplicate method":    replace(t, `"method": "run"`, `"method": "list"`),
		"bad method":          replace(t, `"method": "run"`, `"method": "Run"`),
		"reserved permission": replace(t, `["net.outbound"]`, `["exec"]`),
		"unknown permission":  replace(t, `["net.outbound"]`, `["bogus"]`),
		"dup permission":      replace(t, `["metrics.read"]`, `["metrics.read","metrics.read"]`),
		"trailing":            checksV1 + `{}`,
		"unknown field":       replace(t, `"title"`, `"titel"`),
		"negative minor":      replace(t, `"minor": 2`, `"minor": -1`),
		"missing request":     replace(t, `"request": {"type": "object", "additionalProperties": false},`, ``),
		"oversize":            replace(t, `"description": "Uptime checks"`, `"description": "`+strings.Repeat("x", MaxContractBytes)+`"`),
	}
	for name, s := range rows {
		if _, err := ParseContract([]byte(s)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestContractHashStable(t *testing.T) {
	a := mustParse(t, checksV1)
	reordered := `{"services":[` + strings.TrimSpace(checksV1[strings.Index(checksV1, `{"method": "list"`):strings.LastIndex(checksV1, `]`)]) + `],
   "series":[{"since":0,"unit":"bool","pattern":"check.<name>.up","description":"up"},{"since":1,"unit":"ms","pattern":"check.<name>.latency_ms"}],
   "requires_permissions":["metrics.read"],"description":"Uptime checks","title":"Checks","minor":2,"capability":"checks@1"}`
	b := mustParse(t, reordered)
	if a.Hash() != b.Hash() || len(a.Hash()) != 64 {
		t.Fatalf("%s %s", a.Hash(), b.Hash())
	}
	c := mustParse(t, replace(t, `"minor": 2`, `"minor": 3`))
	if c.Hash() == a.Hash() {
		t.Fatal("hash ignores minor")
	}
}

func TestMatchSeries(t *testing.T) {
	if n, ok := MatchSeries("check.<name>.up", "check.web.prod.up"); !ok || n != "web.prod" {
		t.Fatal(n, ok)
	}
	for _, key := range []string{"check.x.latency_ms", "check..up", "check.up", "other.web.up", "check.Web.up"} {
		if _, ok := MatchSeries("check.<name>.up", key); ok {
			t.Errorf("%q matched", key)
		}
	}
	if n, ok := MatchSeries("<name>.up", "web.up"); !ok || n != "web" {
		t.Fatal(n, ok)
	}
}

func TestSelect(t *testing.T) {
	c := mustParse(t, checksV1)
	for _, q := range []string{"check.*.up", "check.web.up", "check.<name>.up"} {
		m, err := c.Select(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if !m("check.web.up") {
			t.Errorf("%s misses check.web.up", q)
		}
		if m("check.web.latency_ms") || m("internal.x.up") {
			t.Errorf("%s over-matches", q)
		}
	}
	m, _ := c.Select("check.web.up")
	if m("check.db.up") {
		t.Error("literal matched another name")
	}
	for _, q := range []string{"internal.*", "*", "", "check.*", "check.we*b.up", "check.Web.up", "check..up"} {
		if _, err := c.Select(q); err == nil {
			t.Errorf("%q accepted", q)
		}
	}
}

func TestContractHashGolden(t *testing.T) {
	c := mustParse(t, `{"capability":"checks@1","minor":1,"title":"Checks & <more>",
	  "series":[{"pattern":"check.<name>.up","unit":"bool"}],
	  "services":[{"method":"list","request":{"type":"object","additionalProperties":false},
	    "response":{"type":"object","required":["n"],"properties":{"n":{"type":"integer"}}}}]}`)
	const want = "5f033d19ad157c2e45010f0fd68540df83e8d8222b58eb6cf50d9de81c428cb9"
	if got := c.Hash(); got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
}

func TestParseContractRefusesOverlappingSeries(t *testing.T) {
	s := replace(t, `check.<name>.latency_ms`, `check.<name>.x.up`)
	if _, err := ParseContract([]byte(s)); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("%v", err)
	}
	s = replace(t, `check.<name>.latency_ms`, `check.web.<name>`)
	if _, err := ParseContract([]byte(s)); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("crossed: %v", err)
	}
}
