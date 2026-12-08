package regtool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/lint"
)

func firstPartyCatalogDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	capDir := filepath.Join(dir, "checks@1")
	if err := os.MkdirAll(capDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../../plugins/uptime/contracts/checks@1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(capDir, "0.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(capDir, "meta.json"), []byte(`{"default_provider":"uptime"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFirstPartyPluginsLintClean(t *testing.T) {
	dirs, err := filepath.Glob("../../../plugins/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no plugins found: %v", err)
	}
	cat, err := DirCatalog(firstPartyCatalogDir(t), "../../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			fs, err := lint.DirWith(dir, lint.ModeRegistry, lint.Options{Catalog: cat})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				t.Error(f)
			}
		})
	}
}
