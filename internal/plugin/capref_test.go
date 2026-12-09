package plugin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseCapRef(t *testing.T) {
	cases := []struct {
		in   string
		want CapRef
	}{
		{"checks@1", CapRef{"checks", 1, 0}},
		{"checks@1.2", CapRef{"checks", 1, 2}},
		{"disk-health@12.0", CapRef{"disk-health", 12, 0}},
	}
	for _, c := range cases {
		got, err := ParseCapRef(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"Checks@1", "checks@0", "checks", "checks@1.x", "checks@1.2.3", "checks@01", "checks@1.02",
		"c@1", "checks@", "@1", "checks@-1", "checks@1.-1", "checks@99999999999999999999", " checks@1", "checks@1 ", "checks@1\n"} {
		if _, err := ParseCapRef(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCapRefKeyString(t *testing.T) {
	r, _ := ParseCapRef("checks@1.2")
	if r.Key() != "checks@1" || r.String() != "checks@1.2" {
		t.Fatal(r.Key(), r.String())
	}
}

func TestParseCapKeyRefusesMinor(t *testing.T) {
	if _, err := ParseCapKey("checks@1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCapKey("checks@1.0"); err == nil {
		t.Fatal("minor accepted")
	}
}

func capsManifest() Manifest {
	m := validManifest()
	m.HostAPI = "^1.2"
	m.Provides = []string{"checks@1"}
	m.Contracts = map[string]string{"checks@1": hex64}
	m.Requires = []Requirement{{Capability: "notes@1.1"}, {Capability: "stats@2", Optional: true}}
	return m
}

func TestManifestCapsValid(t *testing.T) {
	if err := capsManifest().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestManifestRejectsSelfRequire(t *testing.T) {
	m := capsManifest()
	m.Requires = []Requirement{{Capability: "checks@1.1"}}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "checks@1") {
		t.Fatalf("%v", err)
	}
	m.Requires = []Requirement{{Capability: "checks@2"}}
	if err := m.Validate(); err != nil {
		t.Fatalf("other major: %v", err)
	}
}

func TestManifestCapsRejects(t *testing.T) {
	rows := map[string]func(m *Manifest){
		"minor in provides":    func(m *Manifest) { m.Provides = []string{"checks@1.0"} },
		"bad provides":         func(m *Manifest) { m.Provides = []string{"Checks@1"} },
		"duplicate provides":   func(m *Manifest) { m.Provides = []string{"checks@1", "checks@1"} },
		"bad requires":         func(m *Manifest) { m.Requires = []Requirement{{Capability: "nope"}} },
		"duplicate requires":   func(m *Manifest) { m.Requires = []Requirement{{Capability: "a1@1"}, {Capability: "a1@1.2"}} },
		"contracts missing":    func(m *Manifest) { m.Contracts = nil },
		"contracts extra key":  func(m *Manifest) { m.Contracts["other@1"] = hex64 },
		"contracts bad hash":   func(m *Manifest) { m.Contracts["checks@1"] = "ABC" },
		"contracts upper hash": func(m *Manifest) { m.Contracts["checks@1"] = strings.ToUpper(hex64) },
		"contracts no provide": func(m *Manifest) { m.Provides = nil },
	}
	for name, mut := range rows {
		m := capsManifest()
		mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestManifestRejectsContractsKeyMismatch(t *testing.T) {
	m := capsManifest()
	m.Contracts = map[string]string{"checks@2": hex64}
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "contracts") {
		t.Fatalf("%v", err)
	}
}

func TestManifestRejectsTooManyProvides(t *testing.T) {
	m := capsManifest()
	m.Provides, m.Contracts = nil, map[string]string{}
	for i := 0; i <= MaxContractsPerPlugin; i++ {
		k := "cap" + string(rune('a'+i)) + "@1"
		m.Provides = append(m.Provides, k)
		m.Contracts[k] = hex64
	}
	if err := m.Validate(); err == nil {
		t.Fatal("accepted")
	}
}

func TestSourceManifestRejectsContracts(t *testing.T) {
	m := capsManifest()
	m.Binaries = []Binary{}
	b, _ := json.Marshal(m)
	if _, err := DecodeSourceManifest(b); err == nil || !strings.Contains(err.Error(), "contracts must be empty") {
		t.Fatalf("%v", err)
	}
	m.Contracts = nil
	b, _ = json.Marshal(m)
	if _, err := DecodeSourceManifest(b); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityJSONOmitsContracts(t *testing.T) {
	a := capsManifest()
	b := capsManifest()
	b.Contracts = map[string]string{"checks@1": strings.Repeat("a", 64)}
	ja, _ := a.IdentityJSON()
	jb, _ := b.IdentityJSON()
	if string(ja) != string(jb) || strings.Contains(string(ja), "contracts") || !strings.Contains(string(ja), `"provides"`) {
		t.Fatalf("%s", ja)
	}
	if a.Contracts == nil {
		t.Fatal("receiver mutated")
	}
}

func TestCapsMinAPIError(t *testing.T) {
	m := capsManifest()
	m.HostAPI = "^1.1"
	if err := CapsMinAPIError(m); err == nil || !strings.Contains(err.Error(), "^1.2") {
		t.Fatalf("%v", err)
	}
	m.HostAPI = "^1.2"
	if err := CapsMinAPIError(m); err != nil {
		t.Fatal(err)
	}
	m = validManifest()
	m.HostAPI = "^1.0"
	if err := CapsMinAPIError(m); err != nil {
		t.Fatal(err)
	}
	m.Requires = []Requirement{{Capability: "x1@1"}}
	if err := CapsMinAPIError(m); err == nil {
		t.Fatal("requires below 1.2 accepted")
	}
	m.HostAPI = "garbage"
	if err := CapsMinAPIError(m); err == nil {
		t.Fatal("bad host_api accepted")
	}
	if len(ManifestMinAPIErrors(m)) == 0 {
		t.Fatal("ManifestMinAPIErrors misses it")
	}
}

func TestMethodMinHostAPIForCaps(t *testing.T) {
	if MethodMinHostAPI[MethodCapSeries] != "1.2" || MethodMinHostAPI[MethodCallCapability] != "1.2" {
		t.Fatal(MethodMinHostAPI)
	}
	if HostAPIString() != "1.3" {
		t.Fatal(HostAPIString())
	}
}
