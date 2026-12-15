package capability

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	treeMinor0 = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
	treeMinor1 = `{"capability":"checks@1","minor":1,"title":"Checks","series":[{"pattern":"check.<name>.up"},{"pattern":"check.<name>.latency","since":1}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
	treeBreaking = `{"capability":"checks@1","minor":1,"title":"Checks","series":[{"pattern":"check.<name>.down"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func goodTree(t *testing.T) (capDir, pluginsDir string) {
	t.Helper()
	capDir, pluginsDir = t.TempDir(), t.TempDir()
	writeTree(t, capDir, map[string]string{
		"checks@1/0.json":    treeMinor0,
		"checks@1/1.json":    treeMinor1,
		"checks@1/meta.json": `{"default_provider":"uptime"}`,
	})
	writeTree(t, pluginsDir, map[string]string{
		"uptime/plugin.json":    `{"id":"uptime","provides":["checks@1"]}`,
		"uptime/meta.json":      `{"origin":"first-party"}`,
		"uptime/go.mod":         `module x`,
		"heartbeat/plugin.json": `{"id":"heartbeat","provides":["checks@1"]}`,
		"gpu/plugin.json":       `{"id":"gpu"}`,
		"README.md":             `x`,
	})
	return capDir, pluginsDir
}

func TestProvidersIn(t *testing.T) {
	_, plugins := goodTree(t)
	got, err := ProvidersIn(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || strings.Join(got["checks@1"], ",") != "heartbeat,uptime" {
		t.Fatalf("%v", got)
	}
	if got, err := ProvidersIn(""); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestReadTree(t *testing.T) {
	capDir, plugins := goodTree(t)
	prov, err := ProvidersIn(plugins)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := ReadTree(capDir, prov)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Capability != "checks@1" || ents[0].DefaultProvider != "uptime" || len(ents[0].Minors) != 2 {
		t.Fatalf("%+v", ents)
	}
	if m := ents[0].Minors[1]; m.Minor != 1 || m.SHA256 != m.Contract.Hash() {
		t.Fatalf("%+v", m)
	}
}

func TestReadTreeChecks(t *testing.T) {
	cases := map[string]map[string]string{
		"missing meta":     {"checks@1/0.json": treeMinor0},
		"unknown provider": {"checks@1/0.json": treeMinor0, "checks@1/meta.json": `{"default_provider":"nobody"}`},
		"leading zero":     {"checks@1/01.json": treeMinor0, "checks@1/meta.json": `{"default_provider":"uptime"}`},
		"incompatible":     {"checks@1/0.json": treeMinor0, "checks@1/1.json": treeBreaking, "checks@1/meta.json": `{"default_provider":"uptime"}`},
		"stray file":       {"checks@1/0.json": treeMinor0, "checks@1/notes.txt": `x`, "checks@1/meta.json": `{"default_provider":"uptime"}`},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			capDir := t.TempDir()
			writeTree(t, capDir, files)
			_, err := ReadTree(capDir, map[string][]string{"checks@1": {"uptime"}})
			if err == nil || !strings.Contains(err.Error(), "checks@1") {
				t.Fatalf("%v", err)
			}
		})
	}
	capDir := t.TempDir()
	writeTree(t, capDir, map[string]string{"stray.txt": "x"})
	if _, err := ReadTree(capDir, nil); err == nil {
		t.Fatal("stray top-level file accepted")
	}
}

func TestDirCatalogContract(t *testing.T) {
	capDir, plugins := goodTree(t)
	cat, err := DirCatalog(capDir, plugins)
	if err != nil {
		t.Fatal(err)
	}
	c, h, ok := cat.Contract("checks@1", 0)
	if !ok || h == "" || h != c.Hash() || c.Capability != "checks@1" {
		t.Fatalf("%v %q %v", c, h, ok)
	}
	if _, _, ok := cat.Contract("checks@1", 9); ok {
		t.Fatal("unknown minor")
	}
	if id, verified, ok := cat.DefaultProvider("checks@1"); !ok || id != "uptime" || !verified {
		t.Fatalf("%q %v %v", id, verified, ok)
	}
	if _, verified, ok := cat.DefaultProvider("nope@1"); ok || verified {
		t.Fatal("unknown capability")
	}
	if p := cat.Providers("checks@1"); len(p) != 2 {
		t.Fatalf("%v", p)
	}
}
