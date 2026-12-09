package regtool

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

func digestOf(t *testing.T, dir, gv string) string {
	t.Helper()
	d, err := SourceDigest(dir, gv)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func shippedTree() map[string]string {
	return map[string]string{
		"main.go":          "package main\n",
		"plugin.json":      "{}\n",
		"files/a.txt":      "a",
		"contracts/c.json": "{}",
	}
}

func TestSourceDigestIgnoresTestsDocsTestdata(t *testing.T) {
	d := t.TempDir()
	writeTree(t, d, shippedTree())
	before := digestOf(t, d, "1.27.5")
	if len(before) != 64 {
		t.Fatalf("digest %q", before)
	}
	writeTree(t, d, map[string]string{"x_test.go": "package main", "README.md": "hi", "testdata/a.json": "{}", "sub/testdata/b.txt": "b"})
	if after := digestOf(t, d, "1.27.5"); after != before {
		t.Fatalf("digest changed: %s != %s", after, before)
	}
}

func TestSourceDigestChangesWithShippedFiles(t *testing.T) {
	for name := range shippedTree() {
		d := t.TempDir()
		writeTree(t, d, shippedTree())
		before := digestOf(t, d, "1.27.5")
		writeTree(t, d, map[string]string{name: "changed"})
		if digestOf(t, d, "1.27.5") == before {
			t.Errorf("editing %s did not change digest", name)
		}
	}
	d := t.TempDir()
	writeTree(t, d, shippedTree())
	before := digestOf(t, d, "1.27.5")
	if err := os.Rename(filepath.Join(d, "files/a.txt"), filepath.Join(d, "files/b.txt")); err != nil {
		t.Fatal(err)
	}
	if digestOf(t, d, "1.27.5") == before {
		t.Error("rename did not change digest")
	}
}

func TestSourceDigestChangesWithGoVersion(t *testing.T) {
	d := t.TempDir()
	writeTree(t, d, shippedTree())
	if digestOf(t, d, "1.27.5") == digestOf(t, d, "1.27.6") {
		t.Fatal("go version not part of digest")
	}
}

func TestSourceDigestRejectsSymlink(t *testing.T) {
	d := t.TempDir()
	writeTree(t, d, shippedTree())
	if err := os.Symlink("main.go", filepath.Join(d, "link.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := SourceDigest(d, "1.27.5"); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestGoVersion(t *testing.T) {
	cases := []struct {
		name, mod, want string
		bad             bool
	}{
		{"go only", "module x\n\ngo 1.27.5\n", "1.27.5", false},
		{"toolchain wins", "module x\n\ngo 1.27.5\n\ntoolchain go1.27.6\n", "1.27.6", false},
		{"comment", "module x\n\ngo 1.27.5 // x\n", "1.27.5", false},
		{"toolchain default", "module x\n\ngo 1.27.5\n\ntoolchain default\n", "1.27.5", false},
		{"neither", "module x\n", "", true},
	}
	for _, c := range cases {
		p := filepath.Join(t.TempDir(), "go.mod")
		if err := os.WriteFile(p, []byte(c.mod), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := GoVersion(p)
		if c.bad != (err != nil) || got != c.want {
			t.Errorf("%s: got %q, %v", c.name, got, err)
		}
	}
}

func TestSourceDigestGolden(t *testing.T) {
	d := t.TempDir()
	writeTree(t, d, map[string]string{"main.go": "package main\n", "plugin.json": "{}\n", "files/a.txt": "a"})
	const want = "afa1a06a683107fae9e8465e162a18be1a9283beaf2bf39fbf5f496461ce2adb"
	if got := digestOf(t, d, "1.27.5"); got != want {
		t.Fatalf("digest %s, want %s", got, want)
	}
}
