package plugincheck_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func TestBuildOnlyRunsNoAuthorCode(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "ran")
	_, dir := registry(t)
	put(t, dir, "main.go", strings.Replace(mainGo, "\"context\"\n", "\"context\"\n\t\"os\"\n", 1)+
		"\nfunc init() { os.WriteFile("+strconv.Quote(sentinel)+", []byte(\"init\"), 0o644) }\n")
	put(t, dir, "x_test.go", "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tos.WriteFile("+strconv.Quote(sentinel)+", []byte(\"test\"), 0o644)\n\tos.Exit(m.Run())\n}\n")

	o := opts(t)
	o.BuildOnly = true
	o.Out = t.TempDir()
	if r := check(t, dir, o); len(r.Findings) != 0 || len(r.Skipped) != 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("author code ran in a build-only check")
	}
	for _, arch := range []string{"amd64", "arm64", "arm"} {
		if st, err := os.Stat(filepath.Join(o.Out, "demo", "bin", "linux-"+arch)); err != nil || !st.IsDir() {
			t.Fatalf("linux-%s: %v", arch, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(o.Out, "demo", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Binaries []struct{ OS, Arch, SHA256 string }
	}
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Binaries) != 3 {
		t.Fatalf("%v %s", err, raw)
	}
	for _, b := range m.Binaries {
		if b.OS != "linux" || len(b.SHA256) != 64 {
			t.Fatalf("%+v", b)
		}
	}

	buildOnlyOut := o.Out
	o.BuildOnly = false
	o.Out = t.TempDir()
	if r := check(t, dir, o); len(r.Findings) != 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("control: author code did not run in a full check: %v", err)
	}
	if a, b := treeBytes(t, buildOnlyOut), treeBytes(t, o.Out); a != b {
		t.Fatalf("build-only output differs from the full check's:\n%s\n%s", a, b)
	}
}

func treeBytes(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		lines = append(lines, fmt.Sprintf("%s %o %x", filepath.ToSlash(rel), st.Mode(), sha256.Sum256(b)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func TestBuildOnlyExcludesStatic(t *testing.T) {
	_, dir := registry(t)
	o := opts(t)
	o.Static, o.BuildOnly = true, true
	if _, err := plugincheck.Dir(dir, o); err == nil || !strings.Contains(err.Error(), "Static and BuildOnly exclude each other") {
		t.Fatalf("%v", err)
	}
}

func TestBuildOnlyKeepsBumpRule(t *testing.T) {
	root, dir := registry(t)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	put(t, dir, "main.go", mainGo+"\n// changed\n")
	o := opts(t)
	o.BuildOnly = true
	o.Base = base
	o.Out = t.TempDir()
	if r := check(t, dir, o); ruleList(r) != "bump" {
		t.Fatalf("%+v", r.Findings)
	}
	if ents, err := os.ReadDir(o.Out); err != nil || len(ents) != 0 {
		t.Fatalf("Out not empty after a failed bump: %v %v", ents, err)
	}
}
