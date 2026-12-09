package plugincheck

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const schema1Digest = "bd9a544d36fefed15d1b784c10063377d08286308bb6945510992e0c88806b37"

func TestDigestV2(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"go.mod": "module x\n", "main.go": "package main\n"})
	base, err := SourceDigest(dir, "1.27.5")
	if err != nil {
		t.Fatal(err)
	}
	if base == schema1Digest {
		t.Fatal("schema 2 digest equals schema 1")
	}
	ignored := map[string]string{
		"meta.json": "{}", "x_test.go": "package main\n", "README.md": "hi",
		"testdata/a": "a", "sub/testdata/b": "b", "dist/x/bin": "bin",
	}
	writeTree(t, dir, ignored)
	if d, err := SourceDigest(dir, "1.27.5"); err != nil || d != base {
		t.Fatalf("excluded files changed digest: %v %v", d, err)
	}
	writeTree(t, dir, map[string]string{"go.mod": "module y\n"})
	if d, _ := SourceDigest(dir, "1.27.5"); d == base {
		t.Fatal("go.mod change did not change digest")
	}
	writeTree(t, dir, map[string]string{"go.mod": "module x\n"})
	if d, _ := SourceDigest(dir, "1.27.6"); d == base {
		t.Fatal("go version did not change digest")
	}
	writeTree(t, dir, map[string]string{"sub/meta.json": "{}"})
	if d, _ := SourceDigest(dir, "1.27.5"); d == base {
		t.Fatal("nested meta.json must be included")
	}
}

func TestDigestV2Symlink(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"main.go": "package main\n"})
	if err := os.Symlink("main.go", filepath.Join(dir, "link.go")); err != nil {
		t.Skip(err)
	}
	if _, err := SourceDigest(dir, "1.27.5"); err == nil {
		t.Fatal("symlink accepted")
	}
}
