package regtool

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
)

type emptyCatalog struct{}

func (emptyCatalog) Contract(string, int) (capability.Contract, string, bool) {
	return capability.Contract{}, "", false
}
func (emptyCatalog) DefaultProvider(string) (string, bool, bool) { return "", false, false }
func (emptyCatalog) Providers(string) []string                   { return nil }

func TestCheckWithCatalog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hello")
	src := strings.Replace(manifestSrc, `"host_api": "^1.0"`, `"host_api": "^1.2", "requires": [{"capability": "checks@1"}]`, 1)
	writeFile(t, filepath.Join(dir, "plugin.json"), src, 0o644)
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() {}\n", 0o644)
	err := CheckWith(dir, emptyCatalog{})
	if err == nil || !strings.Contains(err.Error(), "cap-unknown") {
		t.Fatalf("with catalog: %v", err)
	}
	err = Check(dir)
	if err == nil || strings.Contains(err.Error(), "cap-unknown") {
		t.Fatalf("without catalog: %v", err)
	}
}
