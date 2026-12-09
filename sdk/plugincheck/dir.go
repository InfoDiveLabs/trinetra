package plugincheck

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Result is the outcome of Dir: the plugin id, every finding and the registry steps that did not run.
type Result struct {
	ID       string
	Findings []Finding
	Skipped  []string
}

type checker struct {
	ctx       context.Context
	dir       string
	o         Options
	registry  string
	goVersion string
	env       []string
	res       Result
}

func (c *checker) add(rule, format string, a ...any) {
	c.res.Findings = append(c.res.Findings, Finding{Rule: rule, Msg: fmt.Sprintf(format, a...)})
}

func (c *checker) skip(step, why string) {
	c.res.Skipped = append(c.res.Skipped, step+": "+why)
}

func tail(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 2000 {
		s = "..." + s[len(s)-2000:]
	}
	return s
}

func realAbs(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func findRegistry(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if st, err := os.Stat(filepath.Join(d, ".sdk-tool-version")); err == nil && st.Mode().IsRegular() {
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// Dir runs the check on the plugin source directory dir; findings are in the Result, an error means the check could not run.
func Dir(dir string, o Options) (Result, error) {
	abs, err := realAbs(dir)
	if err != nil {
		return Result{}, err
	}
	c := &checker{ctx: context.Background(), dir: abs, o: o, res: Result{ID: filepath.Base(abs)}}
	c.registry = o.Registry
	if c.registry == "" {
		c.registry = findRegistry(abs)
	}
	if c.registry != "" {
		if c.registry, err = realAbs(c.registry); err != nil {
			return Result{}, err
		}
		if c.goVersion, err = readGoVersion(c.registry); err != nil {
			return Result{}, err
		}
	}
	if err := c.runAll(); err != nil {
		return Result{}, err
	}
	return c.res, nil
}

func (c *checker) runAll() error {
	o := c.o
	id := c.res.ID
	if !o.Static {
		cleanup, err := c.setupEnv()
		if err != nil {
			return err
		}
		defer cleanup()
	} else {
		c.env = os.Environ()
	}

	pin := ""
	if !o.Static {
		pin = c.moduleFindings(id)
		if c.registry == "" {
			c.skip("module-path, module-go", "no .sdk-tool-version above "+c.dir)
		}
		if o.SDKDir == "" {
			c.sumFindings()
		}
	}
	moduleClean := len(c.res.Findings) == 0

	raw, err := os.ReadFile(filepath.Join(c.dir, "plugin.json"))
	if err != nil {
		return err
	}
	m, merr := manifest.DecodeSource(raw)
	if merr != nil {
		c.add("manifest", "%v", merr)
	} else {
		c.res.ID = m.ID
		c.manifestFindings(m, pin, moduleClean)
	}

	if merr == nil {
		if err := c.lintFindings(); err != nil {
			return err
		}
	}

	if c.registry != "" {
		c.res.Findings = append(c.res.Findings, metaFindings(c.dir, m.Publisher)...)
	} else {
		c.skip("meta", "no .sdk-tool-version above "+c.dir)
	}

	if err := c.sourceFindings(); err != nil {
		return err
	}

	if !o.Static && len(c.res.Findings) == 0 {
		c.goVetTest()
		if len(c.res.Findings) == 0 {
			c.build(m)
		}
	}
	if !o.Static && c.registry != "" && o.Base != "" && len(c.res.Findings) == 0 {
		return c.bump()
	}
	return nil
}

func (c *checker) setupEnv() (func(), error) {
	gowork := ""
	cleanup := func() {}
	if c.o.SDKDir != "" {
		sdk, err := realAbs(c.o.SDKDir)
		if err != nil {
			return nil, err
		}
		tmp, err := os.MkdirTemp("", "plugincheck-work-")
		if err != nil {
			return nil, err
		}
		cleanup = func() { os.RemoveAll(tmp) }
		ver := c.goVersion
		if ver == "" {
			ver = strings.TrimPrefix(runtime.Version(), "go")
		}
		work := "go " + ver + "\n\nuse (\n\t" + strconv.Quote(sdk) + "\n\t" + strconv.Quote(c.dir) + "\n)\n"
		gowork = filepath.Join(tmp, "go.work")
		if err := os.WriteFile(gowork, []byte(work), 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	c.env = Env(c.goVersion, gowork)
	return cleanup, nil
}

func parseAPI(s string) (major, minor int, err error) {
	_, err = fmt.Sscanf(s, "%d.%d", &major, &minor)
	return
}

func (c *checker) manifestFindings(m manifest.Manifest, pin string, moduleClean bool) {
	if !strings.HasPrefix(filepath.Base(c.dir), "_") && filepath.Base(c.dir) != m.ID {
		c.add("manifest", "plugin directory %q must be named after the manifest id %q", filepath.Base(c.dir), m.ID)
	}
	ceiling := ""
	switch {
	case c.o.Static || c.o.SDKDir != "":
		ceiling = protocol.HostAPIString()
	case pin != "":
		ceiling = SDKHostAPI[pin]
	}
	if ceiling != "" {
		fmaj, fmin, ferr := manifest.HostAPIFloor(m.HostAPI)
		cmaj, cmin, cerr := parseAPI(ceiling)
		if ferr == nil && cerr == nil && (fmaj != cmaj || fmin > cmin) {
			c.add("host-api", "host_api %s needs host API %d.%d, the SDK provides %s", m.HostAPI, fmaj, fmin, ceiling)
		}
	}
	if moduleClean {
		c.embedded(m)
	}
}

func (c *checker) lintFindings() error {
	cat := c.o.Catalog
	if cat == nil && c.registry != "" {
		capDir := filepath.Join(c.registry, "capabilities")
		if st, err := os.Stat(capDir); err != nil || !st.IsDir() {
			c.skip("capabilities", capDir+" is missing")
		} else if cat, err = capability.DirCatalog(capDir, filepath.Join(c.registry, "plugins")); err != nil {
			c.add("catalog", "%v", err)
			cat = nil
		}
	}
	if cat == nil && c.registry == "" && c.o.Catalog == nil {
		c.skip("capabilities", "no .sdk-tool-version above "+c.dir)
	}
	fs, err := Lint(c.dir, ModeRegistry, Options{Catalog: cat, Source: c.o.Source})
	if err != nil {
		c.add("lint", "%v", err)
		return nil
	}
	for _, f := range fs {
		f.Warn = false
		c.res.Findings = append(c.res.Findings, f)
	}
	return nil
}

var moduleLineRe = regexp.MustCompile(`(?m)^module[ \t]+"?([^\s"]+)"?`)

func importPathOf(dir string) string {
	root, ok := goModPath(dir)
	if !ok {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	mm := moduleLineRe.FindSubmatch(b)
	if mm == nil {
		return ""
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." {
		return string(mm[1])
	}
	return path.Join(string(mm[1]), filepath.ToSlash(rel))
}

func (c *checker) sourceFindings() error {
	if c.o.Imports != nil {
		fs, err := c.o.Imports(c.dir, importPathOf(c.dir))
		if err != nil {
			return err
		}
		c.res.Findings = append(c.res.Findings, fs...)
	}
	if c.o.Outside != nil {
		fs, err := c.o.Outside(c.dir)
		if err != nil {
			return err
		}
		c.res.Findings = append(c.res.Findings, fs...)
	}
	return nil
}

func (c *checker) embedded(m manifest.Manifest) {
	want, err := m.IdentityJSON()
	if err != nil {
		c.add("embedded", "%v", err)
		return
	}
	tmp, err := os.MkdirTemp("", "trinetra-check-")
	if err != nil {
		c.add("embedded", "%v", err)
		return
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, manifest.BinaryName(m.ID))
	env := append(append([]string{}, c.env...), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	if c.o.Static {
		env = append(env, "CGO_ENABLED=0")
	}
	bctx, bcancel := context.WithTimeout(c.ctx, 10*time.Minute)
	defer bcancel()
	if so, se, err := run(bctx, "go", []string{"build", "-o", bin, "."}, env, c.dir); err != nil {
		c.add("embedded", "building %s: %v: %s", c.dir, err, tail(append(so, se...)))
		return
	}
	rctx, rcancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer rcancel()
	out, _, err := run(rctx, bin, []string{"manifest"}, []string{}, c.dir)
	if err != nil {
		c.add("embedded", "running `manifest`: %v", err)
		return
	}
	if got := strings.TrimSpace(string(out)); got != strings.TrimSpace(string(want)) {
		c.add("embedded", "embedded manifest differs from plugin.json (embed the same file with //go:embed plugin.json)")
	}
}

func (c *checker) goVetTest() {
	for _, step := range []struct {
		rule string
		args []string
	}{{"vet", []string{"vet", "./..."}}, {"test", []string{"test", "-count=1", "./..."}}} {
		ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
		so, se, err := run(ctx, "go", step.args, c.env, c.dir)
		cancel()
		c.stream(so, se)
		if err != nil {
			c.add(step.rule, "go %s: %v: %s", strings.Join(step.args, " "), err, tail(append(so, se...)))
			return
		}
	}
}

func (c *checker) stream(so, se []byte) {
	if c.o.Stdout != nil {
		c.o.Stdout.Write(so)
	}
	if c.o.Stderr != nil {
		c.o.Stderr.Write(se)
	}
}

func (c *checker) bump() error {
	id := c.res.ID
	if filepath.Join(c.registry, "plugins", id) != c.dir {
		c.skip("bump", c.dir+" is not "+filepath.Join(c.registry, "plugins", id))
		return nil
	}
	base, cleanup, err := BaseTree(c.registry, c.o.Base)
	if err != nil {
		return err
	}
	defer cleanup()
	bf, err := BumpCheck(base, c.registry, []string{id})
	if err != nil {
		return err
	}
	for _, f := range bf {
		c.add("bump", "%s is %s at the base and %s here, but its %s changed; raise the version", f.ID, f.BaseVersion, f.HeadVersion, f.Reason)
	}
	return nil
}
