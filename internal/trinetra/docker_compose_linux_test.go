package trinetra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

type composeTree struct {
	t    *testing.T
	root string
}

func newComposeTree(t *testing.T) *composeTree {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return &composeTree{t: t, root: root}
}

func (c *composeTree) write(rel, body string) string {
	c.t.Helper()
	p := filepath.Join(c.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		c.t.Fatal(err)
	}
	return p
}

func (c *composeTree) chmod(rel string, mode os.FileMode) {
	c.t.Helper()
	if err := os.Chmod(filepath.Join(c.root, rel), mode); err != nil {
		c.t.Fatal(err)
	}
}

func (c *composeTree) project(files ...string) pluginhost.ComposeProject {
	var abs []string
	for _, f := range files {
		abs = append(abs, filepath.Join(c.root, f))
	}
	return pluginhost.ComposeProject{Name: "shop", WorkingDir: c.root, Files: abs}
}

func (c *composeTree) check(p pluginhost.ComposeProject) error {
	return composeCheck(p, os.Geteuid())
}

func wantRefused(t *testing.T, err error, path, rule string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), rule) {
		t.Fatalf("want %q and %q, got %v", path, rule, err)
	}
}

const plainCompose = "services:\n  web:\n    image: nginx\n"

func TestComposeCheckRules(t *testing.T) {
	t.Run("clean tree passes", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", plainCompose)
		c.write(".env", "A=1\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("world-writable file", func(t *testing.T) {
		c := newComposeTree(t)
		p := c.write("compose.yaml", plainCompose)
		c.chmod("compose.yaml", 0o646)
		wantRefused(t, c.check(c.project("compose.yaml")), p, "writable by group or others")
	})
	t.Run("group-writable parent", func(t *testing.T) {
		c := newComposeTree(t)
		p := c.write("sub/compose.yaml", plainCompose)
		c.chmod("sub", 0o775)
		wantRefused(t, c.check(c.project("sub/compose.yaml")), filepath.Join(c.root, "sub"), "writable by group or others")
		_ = p
	})
	t.Run("group-writable ancestor", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("a/b/compose.yaml", plainCompose)
		c.chmod("a", 0o775)
		p := c.project("a/b/compose.yaml")
		p.WorkingDir = filepath.Join(c.root, "a/b")
		wantRefused(t, c.check(p), filepath.Join(c.root, "a"), "writable by group or others")
	})
	t.Run("writable working dir", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("sub/compose.yaml", plainCompose)
		c.write("wd/x", "")
		c.chmod("wd", 0o777)
		p := c.project("sub/compose.yaml")
		p.WorkingDir = filepath.Join(c.root, "wd")
		wantRefused(t, c.check(p), filepath.Join(c.root, "wd"), "writable by group or others")
	})
	t.Run("symlinked file", func(t *testing.T) {
		c := newComposeTree(t)
		real := c.write("real.yaml", plainCompose)
		if err := os.Symlink(real, filepath.Join(c.root, "compose.yaml")); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "compose.yaml"), "is a symlink")
	})
	t.Run("symlinked parent", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("real/compose.yaml", plainCompose)
		if err := os.Symlink(filepath.Join(c.root, "real"), filepath.Join(c.root, "link")); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, c.check(c.project("link/compose.yaml")), filepath.Join(c.root, "link"), "is a symlink")
	})
	t.Run("relative path", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", plainCompose)
		p := c.project()
		p.Files = []string{"compose.yaml"}
		wantRefused(t, c.check(p), "compose.yaml", "not an absolute clean path")
		p.Files = []string{c.root + "/sub/../compose.yaml"}
		wantRefused(t, c.check(p), "/sub/../compose.yaml", "not an absolute clean path")
		p = c.project("compose.yaml")
		p.WorkingDir = "."
		wantRefused(t, c.check(p), "working directory .", "not an absolute clean path")
	})
	t.Run("five files", func(t *testing.T) {
		c := newComposeTree(t)
		for _, f := range []string{"a", "b", "c", "d", "e"} {
			c.write(f+".yaml", plainCompose)
		}
		wantRefused(t, c.check(c.project("a.yaml", "b.yaml", "c.yaml", "d.yaml", "e.yaml")), "5 compose files", "at most 4")
	})
	t.Run("writable .env", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", plainCompose)
		p := c.write(".env", "A=1\n")
		c.chmod(".env", 0o666)
		wantRefused(t, c.check(c.project("compose.yaml")), p, "writable by group or others")
	})
	t.Run("not yaml", func(t *testing.T) {
		c := newComposeTree(t)
		p := c.write("shadow", "root:$6$abc:19000:0:99999:7:::\n")
		wantRefused(t, c.check(c.project("shadow")), p, "does not end in .yml or .yaml")
		p = c.write("shadow.yaml", "root:$6$abc:19000:0:99999:7:::\n")
		err := c.check(c.project("shadow.yaml"))
		wantRefused(t, err, p, "top-level key")
		if strings.Contains(err.Error(), "$6$") {
			t.Fatalf("content leaked: %v", err)
		}
	})
	t.Run("other owner", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root to chown")
		}
		c := newComposeTree(t)
		p := c.write("compose.yaml", plainCompose)
		if err := os.Chown(p, 4242, 4242); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, c.check(c.project("compose.yaml")), p, "owned by uid 4242")
		if err := os.Chown(p, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(c.root, 4242, 4242); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, c.check(c.project("compose.yaml")), c.root, "owned by uid 4242")
	})
	t.Run("sticky root-owned ancestor", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root for a root-owned sticky directory")
		}
		c := newComposeTree(t)
		c.write("tmp/proj/compose.yaml", plainCompose)
		c.chmod("tmp", os.ModeSticky|0o777)
		p := c.project("tmp/proj/compose.yaml")
		p.WorkingDir = filepath.Join(c.root, "tmp/proj")
		if err := c.check(p); err != nil {
			t.Fatalf("sticky ancestor refused: %v", err)
		}
		c.write("tmp/compose.yaml", plainCompose)
		wantRefused(t, c.check(c.project("tmp/compose.yaml")), filepath.Join(c.root, "tmp"), "writable by group or others")
		c.chmod("tmp", 0o777)
		wantRefused(t, c.check(p), filepath.Join(c.root, "tmp"), "writable by group or others")
	})
	t.Run("working dir is /", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", plainCompose)
		p := c.project("compose.yaml")
		p.WorkingDir = "/"
		if _, err := os.Lstat("/.env"); err == nil {
			t.Skip("/.env exists")
		}
		if err := c.check(p); err != nil {
			t.Fatal(err)
		}
	})
}

func TestComposeFileMissing(t *testing.T) {
	c := newComposeTree(t)
	p := c.project("gone.yaml")
	wantRefused(t, c.check(p), "compose file "+filepath.Join(c.root, "gone.yaml")+" was not found", "")
	p.WorkingDir = filepath.Join(c.root, "nowhere")
	wantRefused(t, c.check(p), "working directory "+p.WorkingDir+" was not found", "")
}

func TestComposeReferencesRefused(t *testing.T) {
	for key, compose := range map[string]string{
		"include":    "include:\n  - inc/more.yaml\n" + plainCompose,
		"extends":    "services:\n  web:\n    extends:\n      file: base/common.yml\n      service: web\n",
		"env_file":   "services:\n  web:\n    image: x\n    env_file: web.env\n",
		"label_file": "services:\n  web:\n    image: x\n    label_file: l.txt\n",
		"build":      "services:\n  web:\n    build:\n      context: ctx\n      dockerfile: docker/Dockerfile\n",
		"file":       "services:\n  web:\n    image: x\nsecrets:\n  s:\n    file: ./secret.txt\n",
	} {
		t.Run(key, func(t *testing.T) {
			c := newComposeTree(t)
			c.write("ok.yaml", plainCompose)
			bad := c.write("compose.yaml", compose)
			wantRefused(t, c.check(c.project("ok.yaml", "compose.yaml")), "compose file "+bad, "uses "+key)
		})
	}
}
