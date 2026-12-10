package trinetra

import (
	"errors"
	"fmt"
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

func wantCheckError(t *testing.T, err error, file, key, path, rule string) {
	t.Helper()
	var ce *ComposeCheckError
	if !errors.As(err, &ce) || ce.File != file || ce.Key != key || ce.Path != path || !strings.Contains(ce.Rule, rule) {
		t.Fatalf("want file %q key %q path %q rule %q, got %#v (%v)", file, key, path, rule, ce, err)
	}
}

func TestComposeReferencesFollowed(t *testing.T) {
	for _, c := range []struct{ name, compose, ref, key string }{
		{"include", "include:\n  - inc/more.yaml\n" + plainCompose, "inc/more.yaml", "include[0]"},
		{"extends", "services:\n  web:\n    extends:\n      file: base/common.yml\n      service: web\n", "base/common.yml", "services.web.extends.file"},
		{"env_file", "services:\n  web:\n    image: x\n    env_file: web.env\n", "web.env", "services.web.env_file"},
		{"env_file list", "services:\n  web:\n    image: x\n    env_file:\n      - a.env\n      - web.env\n", "web.env", "services.web.env_file[1]"},
		{"env_file long", "services:\n  web:\n    image: x\n    env_file:\n      - path: web.env\n        required: true\n", "web.env", "services.web.env_file[0].path"},
		{"label_file", "services:\n  web:\n    image: x\n    label_file: [l.txt]\n", "l.txt", "services.web.label_file[0]"},
		{"pre_start", "services:\n  web:\n    image: x\n    pre_start:\n      - image: y\n        env_file: web.env\n", "web.env", "services.web.pre_start[0].env_file"},
		{"secrets", "services:\n  web:\n    image: x\nsecrets:\n  s:\n    file: ./secret.txt\n", "secret.txt", "secrets.s.file"},
		{"configs", "services:\n  web:\n    image: x\nconfigs:\n  c:\n    file: conf\n", "conf", "configs.c.file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ct := newComposeTree(t)
			ct.write("a.env", "")
			ct.write(c.ref, "services:\n  web:\n    image: x\n")
			f := ct.write("compose.yaml", c.compose)
			if err := ct.check(ct.project("compose.yaml")); err != nil {
				t.Fatal(err)
			}
			ct.chmod(c.ref, 0o664)
			wantCheckError(t, ct.check(ct.project("compose.yaml")), f, c.key, filepath.Join(ct.root, c.ref), "writable by group or others")
		})
	}
}

func TestComposeProbesFollowed(t *testing.T) {
	for _, c := range composeProbes {
		if c.want != 'f' {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			ct := newComposeTree(t)
			ct.write("app.env", "")
			ct.write("x", "")
			ct.write("compose.yaml", c.doc)
			if err := ct.check(ct.project("compose.yaml")); err != nil {
				t.Fatal(err)
			}
			ct.chmod("app.env", 0o664)
			ct.chmod("x", 0o664)
			if err := ct.check(ct.project("compose.yaml")); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
				t.Fatalf("non-compliant reference: %v", err)
			}
		})
	}
}

// TestComposeReviewCases holds the review's trees: files named evil are writable by others, and Compose reads them unless the check refuses.
func TestComposeReviewCases(t *testing.T) {
	for _, c := range []struct {
		name, main string
		files      map[string]string
		pass       bool
	}{
		{"A", "files/compose.yaml", map[string]string{"evil:e.env": "", "files/e.env": "", "files/compose.yaml": "services:\n  web:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"C", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: pd\n", "evil:pd/e.env": "", "pd/b.yaml": "services:\n  b:\n    image: nginx\n    env_file: e.env\n", "sub/e.env": "", "sub/i.yaml": "services:\n  i:\n    extends: {file: b.yaml, service: b}\n", "sub/b.yaml": "services:\n  b:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"C2", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: pd\n", "pd/e.env": "", "pd/b.yaml": "services:\n  b:\n    image: nginx\n    env_file: e.env\n", "evil:sub/e.env": "", "sub/i.yaml": "services:\n  i:\n    extends: {file: b.yaml, service: b}\n", "sub/b.yaml": "services:\n  b:\n    image: nginx\n    env_file: e.env\n"}, true},
		{"C3", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: pd\n", "evil:pd/e.env": "", "sub/e.env": "", "sub/i.yaml": "services:\n  i:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"C4", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: pd\n", "evil:pd/n.yaml": plainCompose, "sub/i.yaml": "include: [n.yaml]\n", "sub/n.yaml": plainCompose}, false},
		{"devnull2", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: [/dev/null, sub/i.yaml]\n", "sub/i.yaml": "services:\n  inc:\n    image: nginx\n    env_file: fd/0\n", "sub/fd/0": ""}, false},
		{"E1", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: [\"\", sub/i.yaml]\n", "evil:e.env": "", "sub/e.env": "", "sub/i.yaml": "services:\n  i:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"E2", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: [s1/a.yaml, s2/i.yaml]\n", "evil:s1/e.env": "", "s1/a.yaml": plainCompose, "s2/e.env": "", "s2/i.yaml": "services:\n  i:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"E3", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: /dev/null\n", "sub/e.env": "", "sub/i.yaml": "services:\n  i:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"E4", "compose.yaml", map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx\n    env_file: [\"\"]\n"}, false},
		{"E5", "compose.yaml", map[string]string{"compose.yaml": "include:\n  - path: sub/i.yaml\n    project_directory: p1\n  - path: sub/j.yaml\n    project_directory: p2\n", "evil:p2/e.env": "", "sub/e.env": "", "p1/e.env": "", "sub/i.yaml": "services:\n  i:\n    image: nginx\n    env_file: e.env\n", "sub/j.yaml": "services:\n  j:\n    image: nginx\n    env_file: e.env\n"}, false},
		{"F", "files/compose.yaml", map[string]string{"evil:sub/b.yaml": plainCompose, "files/sub/b.yaml": plainCompose, "files/compose.yaml": "services:\n  web:\n    extends: {file: sub/b.yaml, service: b}\n"}, false},
		{"G", "files/compose.yaml", map[string]string{"evil:i.yaml": plainCompose, "files/i.yaml": plainCompose, "files/compose.yaml": "include: [i.yaml]\n"}, false},
		{"nk", "compose.yaml", map[string]string{"evil:e.env": "", "compose.yaml": "x-a:\n  &a: {env_file: e.env}\nservices:\n  web:\n    image: nginx\n    <<: *a\n"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ct := newComposeTree(t)
			for rel, body := range c.files {
				if r, ok := strings.CutPrefix(rel, "evil:"); ok {
					ct.write(r, body)
					ct.chmod(r, 0o666)
				} else {
					ct.write(rel, body)
				}
			}
			if err := ct.check(ct.project(c.main)); (err == nil) != c.pass {
				t.Fatalf("pass %v, got %v", c.pass, err)
			}
		})
	}
}

func TestComposeBuildNotFollowed(t *testing.T) {
	ct := newComposeTree(t)
	ct.write("ctx/Dockerfile", "FROM x\n")
	ct.chmod("ctx", 0o777)
	ct.write("compose.yaml", "services:\n  web:\n    build:\n      context: ./ctx\n      dockerfile: Dockerfile\n  api:\n    build: ./ctx\n")
	if err := ct.check(ct.project("compose.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestComposeWalk(t *testing.T) {
	t.Run("merged anchor env_file", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "x-common: &c\n  env_file: ./common.env\nservices:\n  web:\n    <<: *c\n    image: x\n")
		c.write("common.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("common.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file", filepath.Join(c.root, "common.env"), "writable")
	})
	t.Run("merge list and alias path", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "x-p: &p ./p.env\nx-a: &a {image: x}\nx-b: &b {env_file: [*p]}\nservices:\n  web:\n    <<: [*a, *b]\n")
		c.write("p.env", "")
		c.chmod("p.env", 0o666)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[0]", filepath.Join(c.root, "p.env"), "writable")
	})
	t.Run("nested include refused", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - a/a.yaml\n"+plainCompose)
		a := c.write("a/a.yaml", "include:\n  - b/b.yaml\n")
		c.write("a/b/b.yaml", plainCompose)
		wantCheckError(t, c.check(c.project("compose.yaml")), a, "include", "", "included or extended")
		c.write("a/a.yaml", "include: []\n"+plainCompose)
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c = newComposeTree(t)
		a = c.write("a.yaml", "include: [c.yaml]\nservices:\n  web:\n    image: nginx\n")
		b := c.write("b.yaml", "include: [a.yaml]\n")
		c.write("c.yaml", "services:\n  web:\n    image: nginx\n")
		wantCheckError(t, c.check(c.project("a.yaml", "b.yaml")), a, "include", "", "included or extended")
		_ = b
		wantCheckError(t, c.check(c.project("b.yaml", "a.yaml")), a, "include", "", "included or extended")
	})
	t.Run("include project_directory", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - path: sub/inc.yaml\n    project_directory: pd\n")
		inc := c.write("sub/inc.yaml", "services:\n  web:\n    image: x\n    env_file: e.env\n")
		c.write("pd/e.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("pd/e.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), inc, "services.web.env_file", filepath.Join(c.root, "pd/e.env"), "writable")
		c.chmod("pd/e.env", 0o644)
		c.write("pd/.env", "")
		c.chmod("pd/.env", 0o666)
		wantRefused(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "pd/.env"), "writable")
	})
	t.Run("included file's .env", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - sub/inc.yaml\n")
		c.write("sub/inc.yaml", plainCompose)
		c.write("sub/.env", "A=1\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("sub/.env", 0o666)
		wantRefused(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "sub/.env"), "writable")
	})
	t.Run("include path list and env_file", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - path: [inc/a.yaml, inc/b.yaml]\n    env_file:\n      - inc.env\n")
		c.write("inc/a.yaml", plainCompose)
		b := c.write("inc/b.yaml", "services:\n  web:\n    env_file: b.env\n")
		c.write("inc/b.env", "")
		c.write("inc.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("inc.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0].env_file[0]", filepath.Join(c.root, "inc.env"), "writable")
		c.chmod("inc.env", 0o644)
		c.chmod("inc/b.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), b, "services.web.env_file", filepath.Join(c.root, "inc/b.env"), "writable")
	})
	t.Run("extends of an extends", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "services:\n  web:\n    extends:\n      file: base/b.yaml\n      service: mid\n")
		c.write("base/b.yaml", "services:\n  mid:\n    extends: {file: c.yaml, service: leaf}\n")
		leaf := c.write("base/c.yaml", "services:\n  leaf:\n    image: x\n    env_file: leaf.env\n")
		c.write("base/leaf.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("base/leaf.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), leaf, "services.leaf.env_file", filepath.Join(c.root, "base/leaf.env"), "writable")
	})
	t.Run("main files resolve against the working directory", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("sub/compose.yaml", "services:\n  web:\n    image: x\n    env_file: w.env\n")
		c.write("sub/w.env", "")
		wantCheckError(t, c.check(c.project("sub/compose.yaml")), f, "services.web.env_file", filepath.Join(c.root, "w.env"), "was not found")
		c.write("w.env", "")
		if err := c.check(c.project("sub/compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.write("sub/compose.yaml", "include:\n  - inc.yaml\n")
		c.write("sub/inc.yaml", plainCompose)
		wantCheckError(t, c.check(c.project("sub/compose.yaml")), f, "include[0]", filepath.Join(c.root, "inc.yaml"), "was not found")
	})
	t.Run("extends cycles: same base passes for Compose to reject, a revisit under another base is refused", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "services:\n  web:\n    extends: {file: compose.yaml, service: base}\n  base:\n    image: x\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.write("sub/compose.yaml", "services:\n  web:\n    extends: {file: "+filepath.Join(c.root, "sub/compose.yaml")+", service: base}\n  base:\n    image: x\n    env_file: e.env\n")
		c.write("e.env", "")
		c.write("sub/e.env", "")
		if err := c.check(c.project("sub/compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("sub/e.env", 0o666)
		wantCheckError(t, c.check(c.project("sub/compose.yaml")), filepath.Join(c.root, "sub/compose.yaml"), "services.base.env_file", filepath.Join(c.root, "sub/e.env"), "writable")
		c.write("sub/compose.yaml", "services:\n  web:\n    extends: {file: sub/a.yaml, service: s}\n")
		a := c.write("sub/a.yaml", "services:\n  s:\n    extends: {file: compose.yaml, service: web}\n")
		wantCheckError(t, c.check(c.project("sub/compose.yaml")), a, "services.s.extends.file", filepath.Join(c.root, "sub/compose.yaml"), "cycle")
		c.write("x.yaml", "services:\n  s:\n    extends: {file: y.yaml, service: s}\n")
		c.write("y.yaml", "services:\n  s:\n    extends: {file: x.yaml, service: s}\n    env_file: y.env\n")
		c.write("y.env", "")
		_ = f
		c.write("compose.yaml", "services:\n  web:\n    extends: {file: x.yaml, service: s}\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("y.env", 0o666)
		wantCheckError(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "y.yaml"), "services.s.env_file", filepath.Join(c.root, "y.env"), "writable")
	})
	t.Run("depth", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "services:\n  web:\n    extends: {file: e1.yaml, service: s}\n")
		for i := 1; i <= 5; i++ {
			c.write(fmt.Sprintf("e%d.yaml", i), fmt.Sprintf("services:\n  s:\n    extends: {file: e%d.yaml, service: s}\n", i+1))
		}
		c.write("e6.yaml", plainCompose)
		wantCheckError(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "e4.yaml"), "services.s.extends.file", filepath.Join(c.root, "e5.yaml"), "deeper than 4")
		c.write("e4.yaml", "services:\n  s:\n    image: x\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("parse cap", func(t *testing.T) {
		c := newComposeTree(t)
		var b strings.Builder
		b.WriteString("include:\n")
		for i := 0; i < 64; i++ {
			c.write(fmt.Sprintf("p%d/x", i), "")
			fmt.Fprintf(&b, "  - {path: inc.yaml, project_directory: p%d}\n", i)
		}
		c.write("inc.yaml", plainCompose)
		f := c.write("compose.yaml", b.String())
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[63].path", filepath.Join(c.root, "inc.yaml"), "more than 64 compose files")
		c.write("compose.yaml", strings.Replace(b.String(), "  - {path: inc.yaml, project_directory: p63}\n", "", 1))
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("/dev/null and empty paths", func(t *testing.T) {
		for compose, want := range map[string][3]string{
			"include:\n  - path: [/dev/null, sub/i.yaml]\n":                          {"include[0].path[0]", "/dev/null", "does not end in .yml or .yaml"},
			"include:\n  - path: sub/i.yaml\n    project_directory: /dev/null\n":     {"include[0].project_directory", "/dev/null", "is not a directory"},
			"services:\n  web:\n    extends: {file: /dev/null, service: b}\n":        {"services.web.extends.file", "/dev/null", "does not end in .yml or .yaml"},
			"include:\n  - path: [\"\", sub/i.yaml]\n":                               {"include[0].path[0]", "", "is empty"},
			"services:\n  web:\n    image: x\n    env_file: [\"\"]\n":                {"services.web.env_file[0]", "", "is empty"},
			"services:\n  web:\n    image: x\nsecrets:\n  s:\n    file: /dev/null\n": {"secrets.s.file", "/dev/null", "is not a regular file"},
		} {
			c := newComposeTree(t)
			c.write("sub/i.yaml", plainCompose)
			f := c.write("compose.yaml", compose)
			wantCheckError(t, c.check(c.project("compose.yaml")), f, want[0], want[1], want[2])
		}
	})
	t.Run("alias bomb", func(t *testing.T) {
		c := newComposeTree(t)
		var b strings.Builder
		b.WriteString("x-a0: &a0 [x.env, x.env]\n")
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&b, "x-a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
		}
		b.WriteString("services:\n  web:\n    image: x\n    environment: *a40\n    pre_start: *a40\n    env_file: *a40\n")
		f := c.write("compose.yaml", b.String())
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[0]", "", "is not a path")
	})
	t.Run("unresolvable paths", func(t *testing.T) {
		for ref, rule := range map[string]string{
			"git@github.com:a/b.git":    "remote",
			"https://example.com/b.git": "remote",
			"oci://registry/x":          "remote",
			"github.com/a/b":            "remote",
			"${DIR}/x.yaml":             "interpolation",
			"$DIR/x.yaml":               "interpolation",
			"~/x.yaml":                  "home directory",
			"/srv/../x.yaml":            "not a clean path",
		} {
			c := newComposeTree(t)
			f := c.write("compose.yaml", "include:\n  - \""+ref+"\"\n")
			wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0]", ref, rule)
		}
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - path: |-\n      x.yaml\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0].path", "", "not a path")
	})
	t.Run("interpolated env_file", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "services:\n  web:\n    image: x\n    env_file: ${E:-a.env}\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file", "${E:-a.env}", "interpolation")
	})
	t.Run("65 files", func(t *testing.T) {
		c := newComposeTree(t)
		var b strings.Builder
		b.WriteString("services:\n  web:\n    image: x\n    env_file:\n")
		for i := 0; i < 64; i++ {
			c.write(fmt.Sprintf("e%d.env", i), "")
			fmt.Fprintf(&b, "      - e%d.env\n", i)
		}
		f := c.write("compose.yaml", b.String())
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[63]", filepath.Join(c.root, "e63.env"), "more than 64 files")
		c.write("compose.yaml", strings.Replace(b.String(), "      - e63.env\n", "", 1))
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("optional env_file", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "services:\n  web:\n    image: x\n    env_file:\n      - path: opt.env\n        required: false\n      - req.env\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[1]", filepath.Join(c.root, "req.env"), "was not found")
		c.write("req.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.write("opt.env", "")
		c.chmod("opt.env", 0o666)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[0].path", filepath.Join(c.root, "opt.env"), "writable")
		c.write("compose.yaml", "services:\n  web:\n    image: x\n    env_file:\n      - path: w/opt.env\n        required: false\n      - path: gone.env\n        required: true\n")
		c.write("w/x", "")
		c.chmod("w", 0o777)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[0].path", filepath.Join(c.root, "w"), "writable")
		c.chmod("w", 0o755)
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file[1].path", filepath.Join(c.root, "gone.env"), "was not found")
	})
	t.Run("merge budget and include merge", func(t *testing.T) {
		c := newComposeTree(t)
		var b strings.Builder
		b.WriteString("x-a0: &a0 {image: x}\n")
		for i := 1; i <= 20; i++ {
			fmt.Fprintf(&b, "x-a%d: &a%d {<<: [*a%d, *a%d]}\n", i, i, i-1, i-1)
		}
		b.WriteString("services:\n  web:\n    <<: *a20\n")
		f := c.write("compose.yaml", b.String())
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "", "", "merges")
		c.write("inc.yaml", plainCompose)
		c.write("compose.yaml", "x-i: &i {path: inc.yaml}\ninclude:\n  - <<: *i\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0]", "", "merge")
	})
	t.Run("symlinked and dev/null env files", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - path: inc.yaml\n    env_file: /dev/null\nservices:\n  web:\n    image: x\n    env_file: l.env\n")
		c.write("inc.yaml", plainCompose)
		real := c.write("real.env", "")
		if err := os.Symlink(real, filepath.Join(c.root, "l.env")); err != nil {
			t.Fatal(err)
		}
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.env_file", filepath.Join(c.root, "l.env"), "symlink")
	})
	t.Run("included file too large or unreadable YAML", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - big.yaml\n")
		c.write("big.yaml", "services: {}\n"+strings.Repeat("# x\n", 1<<18))
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0]", filepath.Join(c.root, "big.yaml"), "over 1 MiB")
		bad := c.write("big.yaml", "services:\n  web:\n    image: a\n      b\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), bad, "line 4", "", "YAML this check does not read")
		bad = c.write("big.yaml", "services:\n  web:\n    !!binary ZW52X2ZpbGU=: x\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), bad, "", "", "YAML tag")
	})
	t.Run("include must not be a directory or non-yaml", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - inc\n")
		c.write("inc/x", "")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0]", filepath.Join(c.root, "inc"), "does not end in .yml or .yaml")
		c.write("compose.yaml", "include:\n  - inc.yaml\n")
		c.write("inc.yaml/x", "")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "include[0]", filepath.Join(c.root, "inc.yaml"), "is not a regular file")
	})
	t.Run("absolute paths", func(t *testing.T) {
		c := newComposeTree(t)
		abs := c.write("abs/x.env", "")
		c.write("compose.yaml", "services:\n  web:\n    image: x\n    env_file: "+abs+"\n")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
	})
}
