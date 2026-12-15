package trinetra

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnprivilegedPluginDataDirIsCreatedPrivate(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "plugins", "demo", "token")
	dir, err := unprivilegedPluginDataDir(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(tokenPath), "data"); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v, want dir 0700", fi.Mode())
	}
	if _, err := unprivilegedPluginDataDir(tokenPath); err != nil {
		t.Fatalf("second call: %v", err)
	}
}
