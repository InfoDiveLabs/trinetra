package plugincheck

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Skipf("git unavailable: git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q", "-b", "main")
	writeTree(t, root, map[string]string{
		".go-version": "1.27.5\n", ".sdk-tool-version": "v0.1.0\n",
		"capabilities/a.json":        "{}",
		"plugins/uptime/plugin.json": `{"id":"uptime","version":"0.1.0"}`, "plugins/uptime/main.go": "package main\n",
		"plugins/disk/plugin.json": `{"id":"disk","version":"0.1.0"}`, "plugins/disk/main.go": "package main\n",
		"plugins/_shared/s.go": "package s\n",
		"other.txt":            "x",
	})
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	return root
}

func headSHA(t *testing.T, root string) string {
	t.Helper()
	sha, err := ResolveBase(root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestResolveBaseRefusesOptions(t *testing.T) {
	root := gitRepo(t)
	out := filepath.Join(root, "x")
	if _, err := ResolveBase(root, "--output="+out); err == nil {
		t.Fatal("option accepted")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("file created")
	}
	if sha, err := ResolveBase(root, "main"); err != nil || len(sha) != 40 {
		t.Fatalf("got %q, %v", sha, err)
	}
}

func TestBaseTree(t *testing.T) {
	root := gitRepo(t)
	sha := headSHA(t, root)
	writeTree(t, root, map[string]string{"plugins/uptime/main.go": "changed\n"})
	dir, cleanup, err := BaseTree(root, sha)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "plugins/uptime/main.go"))
	if err != nil || string(b) != "package main\n" {
		t.Fatalf("got %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.txt")); err == nil {
		t.Fatal("unlisted path unpacked")
	}
	cleanup()
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("cleanup left directory")
	}
}

func TestUntarRefusesEscapes(t *testing.T) {
	for _, name := range []string{"../evil", "/abs/evil", "a/../../evil"} {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
		tw.Write([]byte("x"))
		tw.Close()
		if err := untar(t.TempDir(), &buf); err == nil || !strings.Contains(err.Error(), "escapes") {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

func TestChanged(t *testing.T) {
	root := gitRepo(t)
	sha := headSHA(t, root)
	if ids, all, err := Changed(root, sha); err != nil || all || len(ids) != 0 {
		t.Fatalf("clean: %v %v %v", ids, all, err)
	}
	writeTree(t, root, map[string]string{"plugins/uptime/main.go": "x\n", "plugins/fresh/main.go": "package main\n", "plugins/_shared/s.go": "y\n", "other.txt": "z"})
	ids, all, err := Changed(root, sha)
	if err != nil || all || !reflect.DeepEqual(ids, []string{"fresh", "uptime"}) {
		t.Fatalf("got %v %v %v", ids, all, err)
	}
}

func TestChangedAllOnPinChange(t *testing.T) {
	for _, f := range []string{".go-version", ".sdk-tool-version", "capabilities/a.json", "capabilities/new.json"} {
		root := gitRepo(t)
		sha := headSHA(t, root)
		writeTree(t, root, map[string]string{f: "changed\n"})
		ids, all, err := Changed(root, sha)
		if err != nil || !all || len(ids) != 0 {
			t.Fatalf("%s: got %v %v %v", f, ids, all, err)
		}
	}
}
