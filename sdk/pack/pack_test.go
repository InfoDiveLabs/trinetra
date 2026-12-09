package pack

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const manifestSrc = `{
  "schema": 1,
  "id": "hello",
  "name": "Hello",
  "version": "1.0.0",
  "publisher": "InfoDive",
  "description": "Says hello",
  "host_api": "^1.0",
  "permissions": ["metrics.publish"],
  "binaries": [],
  "contributes": {"files": [{"name": "report.txt", "title": "Report", "content_type": "text/plain"}]}
}`

func writeFile(t *testing.T, p string, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func tarNames(t *testing.T, p string) []string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
}

func hashedBuild(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plugin.json"), manifestSrc, 0o644)
	writeFile(t, filepath.Join(dir, "bin/linux-amd64/trinetra-plugin-hello"), "amd64", 0o755)
	writeFile(t, filepath.Join(dir, "files/report.txt"), "report", 0o644)
	if _, err := FillHashes(dir, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWriteAddsExtraAtRoot(t *testing.T) {
	dir := hashedBuild(t)
	writeFile(t, filepath.Join(dir, "a.sig"), "sig", 0o600)
	out := filepath.Join(t.TempDir(), "p.tgz")
	if _, _, err := Write(dir, "linux", "amd64", out, []string{"a.sig"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tarNames(t, out), ","); got != "a.sig,bin/linux-amd64/trinetra-plugin-hello,files/report.txt,plugin.json" {
		t.Fatal(got)
	}
}

func TestWriteMissingExtraIsAnError(t *testing.T) {
	dir := hashedBuild(t)
	out := filepath.Join(t.TempDir(), "p.tgz")
	if _, _, err := Write(dir, "linux", "amd64", out, []string{"nope.sig"}); err == nil {
		t.Fatal("accepted")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("output written")
	}
}

func TestWriteRefusesExtraOutsideBuildDir(t *testing.T) {
	dir := hashedBuild(t)
	writeFile(t, filepath.Join(filepath.Dir(dir), "outside.sig"), "x", 0o644)
	writeFile(t, filepath.Join(dir, "sub/in.sig"), "x", 0o644)
	for _, name := range []string{"", ".", "..", "../outside.sig", "sub/in.sig", `sub\in.sig`, filepath.Join(filepath.Dir(dir), "outside.sig"), "a..b/../c"} {
		out := filepath.Join(t.TempDir(), "p.tgz")
		if _, _, err := Write(dir, "linux", "amd64", out, []string{name}); err == nil {
			t.Errorf("accepted %q", name)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("output written for %q", name)
		}
	}
}

func TestWriteLeavesNoTempFile(t *testing.T) {
	dir := hashedBuild(t)
	out := t.TempDir()
	if _, _, err := Write(dir, "linux", "arm64", filepath.Join(out, "p.tgz"), nil); err == nil {
		t.Fatal("accepted a platform without a binary")
	}
	if _, _, err := Write(dir, "linux", "amd64", filepath.Join(out, "p.tgz"), nil); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(out)
	if len(ents) != 1 {
		t.Fatalf("%v", ents)
	}
}
