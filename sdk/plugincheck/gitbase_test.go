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

func gitIn(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestChangedRenameDeleteMode(t *testing.T) {
	root := gitRepo(t)
	sha := headSHA(t, root)
	gitIn(t, root, "mv", "plugins/uptime/main.go", "plugins/disk/moved.go")
	ids, all, err := Changed(root, sha)
	if err != nil || all || !reflect.DeepEqual(ids, []string{"disk", "uptime"}) {
		t.Fatalf("rename: %v %v %v", ids, all, err)
	}

	root = gitRepo(t)
	sha = headSHA(t, root)
	gitIn(t, root, "rm", "-q", "plugins/disk/main.go")
	ids, _, err = Changed(root, sha)
	if err != nil || !reflect.DeepEqual(ids, []string{"disk"}) {
		t.Fatalf("delete: %v %v", ids, err)
	}

	root = gitRepo(t)
	sha = headSHA(t, root)
	if err := os.Chmod(filepath.Join(root, "plugins/uptime/main.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	ids, _, err = Changed(root, sha)
	if err != nil || !reflect.DeepEqual(ids, []string{"uptime"}) {
		t.Fatalf("mode: %v %v", ids, err)
	}
}

func TestBaseTreeAbsentPaths(t *testing.T) {
	root := gitRepo(t)
	gitIn(t, root, "rm", "-q", ".sdk-tool-version", "capabilities/a.json")
	gitIn(t, root, "commit", "-q", "-m", "drop")
	dir, cleanup, err := BaseTree(root, headSHA(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := os.Stat(filepath.Join(dir, ".sdk-tool-version")); err == nil {
		t.Fatal("absent pin materialised")
	}
	if _, err := os.Stat(filepath.Join(dir, ".go-version")); err != nil {
		t.Fatal(err)
	}
}

func TestBaseTreeNothingAtBase(t *testing.T) {
	root := t.TempDir()
	gitIn(t, root, "init", "-q")
	writeTree(t, root, map[string]string{"other.txt": "x"})
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "-m", "x")
	dir, cleanup, err := BaseTree(root, headSHA(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := os.Stat(filepath.Join(dir, "other.txt")); err == nil {
		t.Fatal("whole tree archived")
	}
}

func TestShaValidation(t *testing.T) {
	root := gitRepo(t)
	for _, bad := range []string{"", "HEAD", "--output=x", "abc", strings.Repeat("A", 40), strings.Repeat("g", 40), strings.Repeat("a", 41)} {
		if _, _, err := BaseTree(root, bad); err == nil {
			t.Errorf("BaseTree accepted %q", bad)
		}
		if _, _, err := Changed(root, bad); err == nil {
			t.Errorf("Changed accepted %q", bad)
		}
	}
}

func TestResolveBaseDiverged(t *testing.T) {
	root := gitRepo(t)
	fork := headSHA(t, root)
	gitIn(t, root, "checkout", "-q", "-b", "feature")
	writeTree(t, root, map[string]string{"plugins/uptime/main.go": "f\n"})
	gitIn(t, root, "commit", "-q", "-am", "feature")
	gitIn(t, root, "checkout", "-q", "main")
	writeTree(t, root, map[string]string{"plugins/disk/main.go": "m\n"})
	gitIn(t, root, "commit", "-q", "-am", "main")
	mainSHA := headSHA(t, root)
	gitIn(t, root, "checkout", "-q", "feature")
	got, err := ResolveBase(root, "main")
	if err != nil || got != fork || got == mainSHA {
		t.Fatalf("got %q, %v; want %q", got, err, fork)
	}
}

func TestGitEnvScrubbed(t *testing.T) {
	root := gitRepo(t)
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	if _, err := ResolveBase(root, "HEAD"); err != nil {
		t.Fatalf("GIT_DIR leaked: %v", err)
	}
}

func tarOf(t *testing.T, hs ...*tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range hs {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write(make([]byte, h.Size))
		}
	}
	tw.Close()
	return &buf
}

func TestUntarSkipsLinksAndSetuid(t *testing.T) {
	dir := t.TempDir()
	buf := tarOf(t,
		&tar.Header{Name: "plugins/l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		&tar.Header{Name: "plugins/h", Typeflag: tar.TypeLink, Linkname: "plugins/f"},
		&tar.Header{Name: "plugins/f", Typeflag: tar.TypeReg, Mode: 0o4755, Size: 1},
	)
	if err := untar(dir, buf); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"l", "h"} {
		if _, err := os.Lstat(filepath.Join(dir, "plugins", n)); err == nil {
			t.Errorf("%s materialised", n)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "plugins/f"))
	if err != nil || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		t.Fatalf("%v %v", fi, err)
	}
}

func TestUntarBounded(t *testing.T) {
	old := maxArchiveBytes
	maxArchiveBytes = 100
	defer func() { maxArchiveBytes = old }()
	if err := untar(t.TempDir(), tarOf(t, &tar.Header{Name: "plugins/big", Typeflag: tar.TypeReg, Mode: 0o644, Size: 500})); err == nil {
		t.Fatal("oversize entry accepted")
	}
	two := tarOf(t,
		&tar.Header{Name: "plugins/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 60},
		&tar.Header{Name: "plugins/b", Typeflag: tar.TypeReg, Mode: 0o644, Size: 60})
	if err := untar(t.TempDir(), two); err == nil {
		t.Fatal("oversize total accepted")
	}
}
