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
	t.Run("include chain 3 deep", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - a/a.yaml\n"+plainCompose)
		c.write("a/a.yaml", "include:\n  - b/b.yaml\n")
		c.write("a/b/b.yaml", "include:\n  - path: c/c.yaml\n")
		leaf := c.write("a/b/c/c.yaml", "services:\n  s:\n    image: x\n    env_file: leaf.env\n")
		c.write("a/b/c/leaf.env", "")
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.chmod("a/b/c/leaf.env", 0o664)
		wantCheckError(t, c.check(c.project("compose.yaml")), leaf, "services.s.env_file", filepath.Join(c.root, "a/b/c/leaf.env"), "writable")
	})
	t.Run("include project_directory", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - path: sub/inc.yaml\n    project_directory: pd\n")
		inc := c.write("sub/inc.yaml", "include:\n  - more.yaml\nservices:\n  web:\n    image: x\n    env_file: e.env\n")
		c.write("pd/e.env", "")
		c.write("pd/more.yaml", plainCompose)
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
	t.Run("cycle", func(t *testing.T) {
		c := newComposeTree(t)
		f := c.write("compose.yaml", "include:\n  - a.yaml\n")
		a := c.write("a.yaml", "include:\n  - compose.yaml\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), a, "include[0]", f, "cycle")
		c.write("compose.yaml", "services:\n  web:\n    extends: {file: compose.yaml, service: base}\n  base:\n    image: x\n")
		wantCheckError(t, c.check(c.project("compose.yaml")), f, "services.web.extends.file", f, "cycle")
	})
	t.Run("depth", func(t *testing.T) {
		c := newComposeTree(t)
		c.write("compose.yaml", "include:\n  - d1.yaml\n")
		for i := 1; i <= 4; i++ {
			c.write(fmt.Sprintf("d%d.yaml", i), fmt.Sprintf("include:\n  - d%d.yaml\n", i+1))
		}
		c.write("d5.yaml", plainCompose)
		wantCheckError(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "d4.yaml"), "include[0]", filepath.Join(c.root, "d5.yaml"), "deeper than 4")
		c.write("d4.yaml", plainCompose)
		if err := c.check(c.project("compose.yaml")); err != nil {
			t.Fatal(err)
		}
		c.write("compose.yaml", "services:\n  web:\n    extends: {file: e1.yaml, service: s}\n")
		for i := 1; i <= 5; i++ {
			c.write(fmt.Sprintf("e%d.yaml", i), fmt.Sprintf("services:\n  s:\n    extends: {file: e%d.yaml, service: s}\n", i+1))
		}
		wantCheckError(t, c.check(c.project("compose.yaml")), filepath.Join(c.root, "e4.yaml"), "services.s.extends.file", filepath.Join(c.root, "e5.yaml"), "deeper than 4")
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
