package pluginrt

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const checksContract = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`

const checksContractSwapped = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.evil"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`

func contractHash(t *testing.T, src string) string {
	t.Helper()
	c, err := capability.ParseContract([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return c.Hash()
}

func providerManifest(t *testing.T) manifest.Manifest {
	return testManifest("prov", func(m *manifest.Manifest) {
		m.HostAPI = "^1.2"
		m.Provides = []string{"checks@1"}
		m.Contracts = map[string]string{"checks@1": contractHash(t, checksContract)}
	})
}

func contractPackage(t *testing.T, signed bool, contracts map[string]string) []byte {
	t.Helper()
	files := packageFiles(t, providerManifest(t), signed)
	for k, v := range contracts {
		files["contracts/"+k+".json"] = []byte(v)
	}
	return buildPackage(t, files)
}

func TestReadPackageContracts(t *testing.T) {
	data := contractPackage(t, true, map[string]string{"checks@1": checksContract})
	p, err := ReadPackage(bytes.NewReader(data), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, ok := p.Contracts["checks@1"]
	if !ok || len(p.Contracts) != 1 || c.Hash() != p.Manifest.Contracts["checks@1"] {
		t.Fatalf("%+v", p.Contracts)
	}
}

func TestInstallRefusesProvidesWithoutContract(t *testing.T) {
	msg := mustFail(t, contractPackage(t, true, nil))
	if !strings.Contains(msg, "checks@1") {
		t.Fatal(msg)
	}
}

func TestInstallRefusesContractNotPinnedByManifest(t *testing.T) {
	msg := mustFail(t, contractPackage(t, true, map[string]string{"checks@1": checksContractSwapped}))
	if !strings.Contains(msg, "checks@1") || !strings.Contains(msg, "hash") {
		t.Fatal(msg)
	}
}

func TestReadPackageContractEntryRules(t *testing.T) {
	rows := map[string]map[string]string{
		"unprovided contract": {"checks@1": checksContract, "other@1": strings.Replace(checksContract, "checks@1", "other@1", 1)},
		"minor in file name":  {"checks@1.0": checksContract},
		"file name mismatch":  {"checks@1": strings.Replace(checksContract, "checks@1", "checks@2", 1)},
		"not json":            {"checks@1": "nope"},
		"oversize":            {"checks@1": checksContract + strings.Repeat(" ", capability.MaxContractBytes)},
	}
	for name, c := range rows {
		t.Run(name, func(t *testing.T) { mustFail(t, contractPackage(t, true, c)) })
	}
}

func TestReadPackageRejectsContractsWithoutProvides(t *testing.T) {
	files := packageFiles(t, testManifest("demo"), false)
	files["contracts/checks@1.json"] = []byte(checksContract)
	mustFail(t, buildPackage(t, files))
}

func TestVerifyRefusesProvidesBelowHostAPI12(t *testing.T) {
	m := providerManifest(t)
	m.HostAPI = "^1.1"
	files := packageFiles(t, m, true)
	files["contracts/checks@1.json"] = []byte(checksContract)
	p, err := ReadPackage(bytes.NewReader(buildPackage(t, files)), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(p, &fakeRegistry{}, "linux", "amd64", "1.0.0"); err == nil || !strings.Contains(err.Error(), "^1.2") {
		t.Fatalf("%v", err)
	}
}

func devDir(t *testing.T, contracts map[string]string, mutate func(*manifest.Manifest)) string {
	dir := t.TempDir()
	m := providerManifest(t)
	if mutate != nil {
		mutate(&m)
	}
	mb, _ := json.Marshal(m)
	_ = os.WriteFile(filepath.Join(dir, "plugin.json"), mb, 0o644)
	if contracts != nil {
		_ = os.Mkdir(filepath.Join(dir, "contracts"), 0o755)
	}
	for k, v := range contracts {
		_ = os.WriteFile(filepath.Join(dir, "contracts", k+".json"), []byte(v), 0o644)
	}
	return dir
}

func TestDevAttachReadsContractsWithoutHashPin(t *testing.T) {
	e := newEnv(t)
	e.allow = true
	dir := devDir(t, map[string]string{"checks@1": checksContractSwapped}, nil)
	if _, err := e.m.DevAttach(plugin.DevRequest{Dir: dir}); err != nil {
		t.Fatalf("stale hash must not block a dev session: %v", err)
	}
	s, ok := e.m.devSession("prov")
	if !ok || len(s.contracts) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestDevAttachRefusesProvidesWithoutContract(t *testing.T) {
	e := newEnv(t)
	e.allow = true
	if _, err := e.m.DevAttach(plugin.DevRequest{Dir: devDir(t, nil, nil)}); err == nil || !strings.Contains(err.Error(), "checks@1") {
		t.Fatalf("%v", err)
	}
}

func TestDevAttachRefusesProvidesBelowHostAPI12(t *testing.T) {
	e := newEnv(t)
	e.allow = true
	dir := devDir(t, map[string]string{"checks@1": checksContract}, func(m *manifest.Manifest) { m.HostAPI = "^1.1" })
	if _, err := e.m.DevAttach(plugin.DevRequest{Dir: dir}); err == nil || !strings.Contains(err.Error(), "^1.2") {
		t.Fatalf("%v", err)
	}
}
