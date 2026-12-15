package srclint

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	. "github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func rules(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Rule)
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, got []Finding, want ...string) {
	t.Helper()
	sort.Strings(want)
	if g := strings.Join(rules(got), ","); g != strings.Join(want, ",") {
		t.Fatalf("rules = %s, want %s (%v)", g, strings.Join(want, ","), got)
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func goodManifest() manifest.Manifest {
	return manifest.Manifest{
		Schema: 1, ID: "demo", Name: "Demo", Version: "1.0.0", Publisher: "Me", Description: "Demo plugin", License: "Apache-2.0",
		Homepage: "https://example.com/demo", HostAPI: "^1.0", Permissions: []manifest.Permission{manifest.PermMetricsPublish},
		PermissionReasons: map[manifest.Permission]string{manifest.PermMetricsPublish: "publishes demo series"},
	}
}

func scopedManifest(perms []manifest.Permission, logs []string, res *manifest.Resources) manifest.Manifest {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = perms
	m.LogFiles = logs
	m.Resources = res
	m.PermissionReasons = map[manifest.Permission]string{}
	for _, p := range perms {
		m.PermissionReasons[p] = "needed"
	}
	return m
}

type fakeCat struct {
	contracts map[string]capability.Contract
	defID     string
	verified  bool
}

func (f fakeCat) Contract(key string, minor int) (capability.Contract, string, bool) {
	c, ok := f.contracts[key]
	if !ok || c.Minor != minor {
		return capability.Contract{}, "", false
	}
	return c, c.Hash(), true
}

func (f fakeCat) DefaultProvider(string) (string, bool, bool) {
	return f.defID, f.verified, f.defID != ""
}

func (f fakeCat) Providers(string) []string { return nil }

func mustContract(t *testing.T, s string) capability.Contract {
	t.Helper()
	c, err := capability.ParseContract([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func catWith(t *testing.T, s string) fakeCat {
	c := mustContract(t, s)
	return fakeCat{contracts: map[string]capability.Contract{c.Capability: c}, defID: "uptime", verified: true}
}

const checksContract = `{"capability":"checks@1","minor":0,"title":"Checks","requires_permissions":["metrics.read"],
 "series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}},
             {"method":"run","request":{"type":"object"},"response":{"type":"object"}}]}`

func mkdir(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
}
