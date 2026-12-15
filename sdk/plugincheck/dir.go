package plugincheck

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	Notes    []string
}

type checker struct {
	ctx       context.Context
	dir       string
	o         Options
	registry  string
	goVersion string
	env       []string
	res       Result
	stage     string
	staged    string
	record    map[string]string
}

func (c *checker) add(rule, format string, a ...any) {
	c.res.Findings = append(c.res.Findings, Finding{Rule: rule, Msg: fmt.Sprintf(format, a...)})
}

func (c *checker) skip(step, why string) {
	c.res.Skipped = append(c.res.Skipped, step+": "+why)
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)?|\x1b.?`)
)

// tail returns the last 2000 bytes of tool output, cleaned.
func tail(b []byte) string {
	s := strings.TrimSpace(ansiRe.ReplaceAllString(string(b), ""))
	if len(s) > 2000 {
		s = "..." + strings.ToValidUTF8(s[len(s)-2000:], "")
	}
	return clean([]byte(s))
}

// clean removes control characters and escape sequences and neutralizes lines that start a workflow command.
func clean(b []byte) string {
	s := ansiRe.ReplaceAllString(string(b), "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "::") {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

func realAbs(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func findRegistry(dir string) string {
	for d := filepath.Dir(dir); ; d = filepath.Dir(d) {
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
		if want := filepath.Join(c.registry, "plugins", filepath.Base(abs)); abs != want {
			c.add("registry-layout", "%s must be %s to be checked against the registry at %s", abs, want, c.registry)
		}
	}
	if err := c.runAll(); err != nil {
		return Result{}, err
	}
	return c.res, nil
}

func (c *checker) runAll() error {
	o := c.o
	if o.Static && o.BuildOnly {
		return errors.New("Static and BuildOnly exclude each other")
	}
	var err error
	var cleanup func()
	if o.Static {
		c.env = os.Environ()
		cleanup = func() {}
	} else if c.env, cleanup, err = c.envFor(c.dir, ""); err != nil {
		return err
	}
	defer cleanup()

	pin := ""
	if !o.Static {
		n := len(c.res.Findings)
		pin = c.moduleFindings(c.res.ID)
		if c.registry == "" {
			c.skip("module-path, module-go", "no .sdk-tool-version above "+c.dir)
		}
		if o.SDKDir == "" && len(c.res.Findings) == n {
			c.sumFindings()
		}
	}

	raw, err := os.ReadFile(filepath.Join(c.dir, "plugin.json"))
	if err != nil {
		return err
	}
	m, merr := manifest.DecodeSource(raw)
	if merr != nil {
		c.add("manifest", "%v", merr)
	} else {
		c.res.ID = m.ID
		c.manifestFindings(m, pin)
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

	if o.Static {
		if merr == nil {
			c.embedded(m, c.dir, c.env)
		}
		return nil
	}
	if len(c.res.Findings) == 0 {
		stage, err := os.MkdirTemp("", "plugincheck-stage-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		c.stage = stage
		if err := c.dynamic(m); err != nil {
			return err
		}
	}
	if c.registry != "" && o.Base != "" && len(c.res.Findings) == 0 {
		if err := c.bump(); err != nil {
			return err
		}
	}
	if len(c.res.Findings) == 0 {
		c.publish()
	}
	return nil
}

// dynamic builds from a pristine copy first, then lets the author's code run.
func (c *checker) dynamic(m manifest.Manifest) error {
	before, err := SourceDigest(c.dir, c.goVersion)
	if err != nil {
		c.add("tree-modified", "%v", err)
		return nil
	}
	tmp, err := os.MkdirTemp("", "plugincheck-copy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		return err
	}
	copyDir := filepath.Join(tmp, "plugin")
	if err := copyTree(c.dir, copyDir); err != nil {
		c.add("build", "copying the plugin tree: %v", err)
		return nil
	}
	buildEnv, cleanup, err := c.envFor(copyDir, filepath.Join(tmp, "gocache-build"))
	if err != nil {
		return err
	}
	defer cleanup()
	c.build(m, copyDir, buildEnv)
	if len(c.res.Findings) != 0 {
		return nil
	}
	if c.o.BuildOnly {
		return nil
	}
	c.embedded(m, copyDir, buildEnv)
	if len(c.res.Findings) != 0 {
		return nil
	}
	testEnv, tcleanup, err := c.envFor(c.dir, filepath.Join(tmp, "gocache-test"))
	if err != nil {
		return err
	}
	defer tcleanup()
	c.goVetTest(testEnv)
	c.verifyStage()
	if after, err := SourceDigest(c.dir, c.goVersion); err != nil || after != before {
		c.add("tree-modified", "the plugin tree changed while its tests ran; the artifact was built from the tree as reviewed")
	}
	return nil
}

func (c *checker) envFor(dir, gocache string) ([]string, func(), error) {
	gowork := ""
	cleanup := func() {}
	if c.o.SDKDir != "" {
		sdk, err := realAbs(c.o.SDKDir)
		if err != nil {
			return nil, nil, err
		}
		tmp, err := os.MkdirTemp("", "plugincheck-work-")
		if err != nil {
			return nil, nil, err
		}
		cleanup = func() { os.RemoveAll(tmp) }
		ver := c.goVersion
		if ver == "" {
			ver = strings.TrimPrefix(runtime.Version(), "go")
		}
		work := "go " + ver + "\n\nuse (\n\t" + strconv.Quote(sdk) + "\n\t" + strconv.Quote(dir) + "\n)\n"
		gowork = filepath.Join(tmp, "go.work")
		if err := os.WriteFile(gowork, []byte(work), 0o600); err != nil {
			cleanup()
			return nil, nil, err
		}
	}
	env := Env(c.goVersion, gowork)
	if gocache != "" {
		kept := env[:0:0]
		for _, e := range env {
			if !strings.HasPrefix(e, "GOCACHE=") {
				kept = append(kept, e)
			}
		}
		env = append(kept, "GOCACHE="+gocache)
	}
	return env, cleanup, nil
}

func parseAPI(s string) (major, minor int, err error) {
	_, err = fmt.Sscanf(s, "%d.%d", &major, &minor)
	return
}

func (c *checker) manifestFindings(m manifest.Manifest, pin string) {
	if base := filepath.Base(c.dir); base != m.ID && !(c.o.Static && strings.HasPrefix(base, "_")) {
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
}

func (c *checker) lintFindings() error {
	cat := c.o.Catalog
	if cat == nil && c.registry != "" {
		capDir := filepath.Join(c.registry, "capabilities")
		if st, err := os.Stat(capDir); err != nil || !st.IsDir() {
			c.add("catalog", "%s is missing", capDir)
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
	fs, notes := splitNotes(fs)
	c.res.Notes = append(c.res.Notes, notes...)
	for _, f := range fs {
		if f.Rule == "cap-catalog" && c.registry == "" {
			c.skip("cap-catalog", "no .sdk-tool-version above "+c.dir)
			continue
		}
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
			c.add("imports", "%v", err)
		}
		c.res.Findings = append(c.res.Findings, fs...)
	}
	if c.o.Outside != nil {
		fs, err := c.o.Outside(c.dir)
		if err != nil {
			c.add("outside-dir", "%v", err)
		}
		c.res.Findings = append(c.res.Findings, fs...)
	}
	return nil
}

func (c *checker) embedded(m manifest.Manifest, srcDir string, baseEnv []string) {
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
	env := append(append([]string{}, baseEnv...), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	if c.o.Static {
		env = append(env, "CGO_ENABLED=0")
	}
	bctx, bcancel := context.WithTimeout(c.ctx, 10*time.Minute)
	defer bcancel()
	if so, se, err := run(bctx, "go", []string{"build", "-buildvcs=false", "-o", bin, "."}, env, srcDir); err != nil {
		c.add("embedded", "building %s: %v: %s", c.dir, err, tail(append(append([]byte{}, so...), se...)))
		return
	}
	rctx, rcancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer rcancel()
	out, _, err := run(rctx, bin, []string{"manifest"}, []string{}, tmp)
	if err != nil {
		c.add("embedded", "running `manifest`: %v", err)
		return
	}
	if got := strings.TrimSpace(string(out)); got != strings.TrimSpace(string(want)) {
		c.add("embedded", "embedded manifest differs from plugin.json (embed the same file with //go:embed plugin.json)")
	}
}

func (c *checker) goVetTest(env []string) {
	for _, step := range []struct {
		rule string
		args []string
	}{{"vet", []string{"vet", "./..."}}, {"test", []string{"test", "-count=1", "./..."}}} {
		ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
		so, se, err := run(ctx, "go", step.args, env, c.dir)
		cancel()
		c.stream(so, se)
		if err != nil {
			c.add(step.rule, "go %s: %v: %s", strings.Join(step.args, " "), err, tail(append(append([]byte{}, so...), se...)))
			return
		}
	}
}

func (c *checker) stream(so, se []byte) {
	if c.o.Stdout != nil {
		io.WriteString(c.o.Stdout, clean(so))
	}
	if c.o.Stderr != nil {
		io.WriteString(c.o.Stderr, clean(se))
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
