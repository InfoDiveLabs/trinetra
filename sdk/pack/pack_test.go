package pack

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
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

func TestWriteLeavesNoTempFileWhenRenameFails(t *testing.T) {
	dir := hashedBuild(t)
	out := t.TempDir()
	target := filepath.Join(out, "existing")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Write(dir, "linux", "amd64", target, nil); err == nil {
		t.Fatal("wrote over a directory")
	}
	ents, _ := os.ReadDir(out)
	if len(ents) != 1 || ents[0].Name() != "existing" {
		t.Fatalf("%v", ents)
	}
}

func TestWriteRefusesBadExtras(t *testing.T) {
	dir := hashedBuild(t)
	writeFile(t, filepath.Join(dir, "a.sig"), "x", 0o644)
	if err := os.Symlink("a.sig", filepath.Join(dir, "link.sig")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{{"link.sig"}, {"adir"}, {"a.sig", "a.sig"}, {"plugin.json"}, {"files"}} {
		out := filepath.Join(t.TempDir(), "p.tgz")
		_, _, err := Write(dir, "linux", "amd64", out, extra)
		var ee *ExtraError
		if !errors.As(err, &ee) {
			t.Errorf("%v: %v", extra, err)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%v: output written", extra)
		}
	}
}

func TestHashFillsBinaries(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plugin.json"), manifestSrc, 0o644)
	writeFile(t, filepath.Join(dir, "bin/linux-amd64/trinetra-plugin-hello"), "amd64", 0o755)
	writeFile(t, filepath.Join(dir, "bin/linux-arm64/trinetra-plugin-hello"), "arm64", 0o755)
	m, err := FillHashes(dir, "plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Binaries) != 2 || m.Binaries[0].Arch != "amd64" || m.Binaries[1].Arch != "arm64" || m.Binaries[0].Size != 5 {
		t.Fatalf("binaries = %+v", m.Binaries)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if _, err := manifest.Decode(b); err != nil {
		t.Fatalf("rewritten manifest invalid: %v", err)
	}
	os.RemoveAll(filepath.Join(dir, "bin"))
	if _, err := FillHashes(dir, "plugin.json"); err == nil {
		t.Fatal("manifest without binaries accepted")
	}
}

func TestWriteDeterministic(t *testing.T) {
	dir := hashedBuild(t)
	out := t.TempDir()
	s1, n1, err := Write(dir, "linux", "amd64", filepath.Join(out, "a.tgz"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s2, n2, err := Write(dir, "linux", "amd64", filepath.Join(out, "b.tgz"), nil)
	if err != nil || s1 != s2 || n1 != n2 || n1 == 0 {
		t.Fatalf("not deterministic: %s %s %v", s1, s2, err)
	}
	a, _ := os.ReadFile(filepath.Join(out, "a.tgz"))
	b, _ := os.ReadFile(filepath.Join(out, "b.tgz"))
	if string(a) != string(b) {
		t.Fatal("bytes differ")
	}
}

func TestWriteRefusesStaleBinary(t *testing.T) {
	dir := hashedBuild(t)
	writeFile(t, filepath.Join(dir, "bin/linux-amd64/trinetra-plugin-hello"), "changed", 0o755)
	if _, _, err := Write(dir, "linux", "amd64", filepath.Join(t.TempDir(), "x.tgz"), nil); err == nil {
		t.Fatal("stale binary packaged")
	}
	if _, _, err := Write(dir, "linux", "arm", filepath.Join(t.TempDir(), "x.tgz"), nil); err == nil {
		t.Fatal("missing platform packaged")
	}
}
