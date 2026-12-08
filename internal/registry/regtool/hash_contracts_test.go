package regtool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const helloContract = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`

func providerBuild(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := strings.Replace(manifestSrc, `"host_api": "^1.0"`, `"host_api": "^1.2", "provides": ["checks@1"]`, 1)
	writeFile(t, filepath.Join(dir, "plugin.json"), src, 0o644)
	writeFile(t, filepath.Join(dir, "bin/linux-amd64/trinetra-plugin-hello"), "amd64", 0o755)
	writeFile(t, filepath.Join(dir, "files/report.txt"), "report", 0o644)
	writeFile(t, filepath.Join(dir, "contracts/checks@1.json"), helloContract, 0o644)
	return dir
}

func TestFillHashesPinsContracts(t *testing.T) {
	dir := providerBuild(t)
	m, err := FillHashes(dir, "plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := capability.ParseContract([]byte(helloContract))
	if err != nil {
		t.Fatal(err)
	}
	if m.Contracts["checks@1"] != c.Hash() || len(m.Contracts) != 1 {
		t.Fatalf("%v", m.Contracts)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if _, err := plugin.DecodeManifest(b); err != nil {
		t.Fatal(err)
	}
}

func TestFillHashesRefusesProvidesWithoutContract(t *testing.T) {
	dir := providerBuild(t)
	_ = os.Remove(filepath.Join(dir, "contracts/checks@1.json"))
	if _, err := FillHashes(dir, "plugin.json"); err == nil {
		t.Fatal("accepted")
	}
}

func TestFillHashesRefusesBadContract(t *testing.T) {
	dir := providerBuild(t)
	writeFile(t, filepath.Join(dir, "contracts/checks@1.json"), `{"capability":"checks@1"}`, 0o644)
	if _, err := FillHashes(dir, "plugin.json"); err == nil {
		t.Fatal("accepted")
	}
}

func TestPackageCarriesContracts(t *testing.T) {
	dir := providerBuild(t)
	if _, err := FillHashes(dir, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "p.tgz")
	if _, _, err := PackageUnsigned(dir, "linux", "amd64", out); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	p, err := pluginrt.ReadPackage(f, t.TempDir())
	if err != nil || len(p.Contracts) != 1 {
		t.Fatalf("%v %v", p.Contracts, err)
	}
}

func TestPackageRefusesContractHashMismatch(t *testing.T) {
	dir := providerBuild(t)
	if _, err := FillHashes(dir, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "contracts/checks@1.json"), strings.Replace(helloContract, "check.<name>.up", "check.<name>.down", 1), 0o644)
	if _, _, err := PackageUnsigned(dir, "linux", "amd64", filepath.Join(t.TempDir(), "p.tgz")); err == nil || !strings.Contains(err.Error(), "checks@1") {
		t.Fatalf("%v", err)
	}
}
