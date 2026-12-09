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

func TestDigestV2Golden(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"go.mod": "module x\n", "main.go": "package main\n"})
	got, err := SourceDigest(dir, "1.27.5")
	if err != nil || got != goldenDigest {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestDigestV2Boundary(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeTree(t, a, map[string]string{"a": "bc", "ab": "c"})
	writeTree(t, b, map[string]string{"a": "b", "ab": "cc"})
	c := t.TempDir()
	writeTree(t, c, map[string]string{"a": "bc"})
	da, _ := SourceDigest(a, "1")
	db, _ := SourceDigest(b, "1")
	dc, _ := SourceDigest(c, "1")
	if da == db || da == dc {
		t.Fatal("digest ambiguous across file boundaries")
	}
}

func TestDigestV2NestedDistIncluded(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"main.go": "package main\n"})
	base, _ := SourceDigest(dir, "1")
	writeTree(t, dir, map[string]string{"sub/dist/x": "x"})
	if d, _ := SourceDigest(dir, "1"); d == base {
		t.Fatal("nested dist excluded")
	}
}

func TestDigestV2SymlinkRoot(t *testing.T) {
	real, links := t.TempDir(), t.TempDir()
	writeTree(t, real, map[string]string{"main.go": "package main\n"})
	link := filepath.Join(links, "p")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if _, err := SourceDigest(link, "1"); err == nil {
		t.Fatal("symlinked plugin root accepted")
	}
}

func TestReadGoVersion(t *testing.T) {
	for v, ok := range map[string]bool{"1.27.5": true, "1.27": false, "1.27.5-rc1": false, "go1.27.5": false, "1.27.5\nx": false, "": false, "../x": false} {
		root := t.TempDir()
		writeTree(t, root, map[string]string{".go-version": v + "\n"})
		if v == "1.27.5\nx" {
			writeTree(t, root, map[string]string{".go-version": v})
		}
		_, err := readGoVersion(root)
		if (err == nil) != ok {
			t.Errorf("%q: err=%v", v, err)
		}
	}
}

const goldenDigest = "532232083bea2ff51d4b5b3a54206533c3418096b15d89c6d0351ca39047bbda"
