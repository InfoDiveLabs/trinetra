package plugincheck_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

func goVer(t *testing.T) string {
	t.Helper()
	v := strings.TrimPrefix(runtime.Version(), "go")
	if strings.Count(v, ".") != 2 || strings.ContainsAny(v, " -") {
		t.Skipf("toolchain %s is not a release", runtime.Version())
	}
	return v
}

func sdkDir(t *testing.T) string {
	t.Helper()
	_, f, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(f))
}

func put(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const metaJSON = `{"origin": "first-party", "maintainers": ["Suraj-Tiwari"], "security_contact": "https://github.com/InfoDiveLabs/trinetra-plugins/security/advisories/new"}`

const pluginJSON = `{
  "schema": 1, "id": "demo", "name": "Demo", "version": "1.0.0", "publisher": "InfoDiveLabs",
  "description": "Demo plugin.", "license": "Apache-2.0", "homepage": "https://example.com/demo",
  "host_api": "^1.0", "permissions": [], "binaries": [], "contributes": {}
}
`

const mainGo = `package main

import (
	"context"
	_ "embed"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	_ = pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}).Run(context.Background())
}
`

const sdkPath = "github.com/InfoDiveLabs/trinetra/sdk"

func goMod(t *testing.T, id, extra string) string {
	return "module github.com/InfoDiveLabs/trinetra-plugins/plugins/" + id + "\n\ngo " + goVer(t) + "\n\nrequire " + sdkPath + " v0.1.0\n" + extra
}

// registry writes a registry root holding the plugin demo and returns the root and the plugin directory.
func registry(t *testing.T) (root, dir string) {
	t.Helper()
	return registryNamed(t, "demo")
}

func registryNamed(t *testing.T, name string) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	put(t, root, ".go-version", goVer(t)+"\n")
	put(t, root, ".sdk-tool-version", "v0.1.0\n")
	if err := os.MkdirAll(filepath.Join(root, "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := "plugins/" + name + "/"
	put(t, root, d+"plugin.json", pluginJSON)
	put(t, root, d+"main.go", mainGo)
	put(t, root, d+"go.mod", goMod(t, name, ""))
	put(t, root, d+"meta.json", metaJSON)
	put(t, root, d+"README.md", "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n")
	return root, filepath.Join(root, "plugins", name)
}

func opts(t *testing.T) plugincheck.Options {
	return plugincheck.Options{SDKDir: sdkDir(t), Source: srclint.Source, Imports: srclint.Imports, Outside: srclint.Outside}
}

func ruleList(r plugincheck.Result) string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.Rule)
	}
	return strings.Join(out, ",")
}

func check(t *testing.T, dir string, o plugincheck.Options) plugincheck.Result {
	t.Helper()
	r, err := plugincheck.Dir(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCleanPluginPasses(t *testing.T) {
	_, dir := registry(t)
	o := opts(t)
	o.Out = t.TempDir()
	r := check(t, dir, o)
	if len(r.Findings) != 0 || r.ID != "demo" {
		t.Fatalf("%+v", r)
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
}

func TestModuleRules(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(t *testing.T, dir string)
		rule   string
	}{
		"replace": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", goMod(t, "demo", "\nreplace github.com/x/y => ../y\n"))
		}, "module-directive"},
		"exclude": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", goMod(t, "demo", "\nexclude github.com/x/y v1.0.0\n"))
		}, "module-directive"},
		"retract": {func(t *testing.T, dir string) { put(t, dir, "go.mod", goMod(t, "demo", "\nretract v1.0.0\n")) }, "module-directive"},
		"tool":    {func(t *testing.T, dir string) { put(t, dir, "go.mod", goMod(t, "demo", "\ntool example.com/t\n")) }, "module-directive"},
		"godebug": {func(t *testing.T, dir string) { put(t, dir, "go.mod", goMod(t, "demo", "\ngodebug x=1\n")) }, "module-directive"},
		"toolchain": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", goMod(t, "demo", "\ntoolchain go1.99\n"))
		}, "module-directive"},
		"pseudo-version": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", strings.Replace(goMod(t, "demo", ""), "v0.1.0", "v0.1.1-0.20240101000000-abcdefabcdef", 1))
		}, "module-require"},
		"second require": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", goMod(t, "demo", "require github.com/x/y v1.0.0\n"))
		}, "module-require"},
		"go line": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", strings.Replace(goMod(t, "demo", ""), "go "+goVer(t), "go 1.26", 1))
		}, "module-go"},
		"ignore": {func(t *testing.T, dir string) { put(t, dir, "go.mod", goMod(t, "demo", "\nignore ./hidden\n")) }, "module-directive"},
		"vendor symlink": {func(t *testing.T, dir string) {
			put(t, dir, "../../elsewhere/x", "")
			if err := os.Symlink(filepath.Join(dir, "..", "..", "elsewhere"), filepath.Join(dir, "vendor")); err != nil {
				t.Fatal(err)
			}
		}, "module-nested"},
		"nested go.mod": {func(t *testing.T, dir string) { put(t, dir, "sub/go.mod", "module x\n") }, "module-nested"},
		"vendor":        {func(t *testing.T, dir string) { put(t, dir, "vendor/modules.txt", "") }, "module-nested"},
		"other module path": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", strings.Replace(goMod(t, "demo", ""), "plugins/demo", "plugins/other", 1))
		}, "module-path"},
		"quoted sdk path": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", strings.Replace(goMod(t, "demo", ""), "require "+sdkPath, "require \""+sdkPath+"\"", 1))
		}, "module-require"},
		"single-line require": {func(t *testing.T, dir string) { put(t, dir, "go.mod", goMod(t, "demo", "")) }, ""},
		"unknown sdk": {func(t *testing.T, dir string) {
			put(t, dir, "go.mod", strings.Replace(goMod(t, "demo", ""), "v0.1.0", "v0.9.0", 1))
		}, "sdk-version"},
	} {
		t.Run(name, func(t *testing.T) {
			_, dir := registry(t)
			tc.mutate(t, dir)
			if r := check(t, dir, opts(t)); ruleList(r) != tc.rule {
				t.Fatalf("rules = %s, want %s: %+v", ruleList(r), tc.rule, r.Findings)
			}
		})
	}
}

func TestMetaRules(t *testing.T) {
	for name, tc := range map[string]struct{ meta, rule string }{
		"unknown field":                {`{"origin":"first-party","maintainers":["a"],"security_contact":"a@b.c","x":1}`, "meta"},
		"no maintainers":               {`{"origin":"first-party","maintainers":[],"security_contact":"a@b.c"}`, "meta"},
		"origin internal":              {`{"origin":"internal","maintainers":["a"],"security_contact":"a@b.c"}`, "meta"},
		"community under InfoDiveLabs": {`{"origin":"community","maintainers":["a"],"security_contact":"a@b.c"}`, "publisher-origin"},
		"bad maintainer":               {`{"origin":"first-party","maintainers":["-a b"],"security_contact":"a@b.c"}`, "meta"},
		"http contact":                 {`{"origin":"first-party","maintainers":["a"],"security_contact":"http://x.y"}`, "meta"},
	} {
		t.Run(name, func(t *testing.T) {
			_, dir := registry(t)
			put(t, dir, "meta.json", tc.meta)
			if r := check(t, dir, opts(t)); ruleList(r) != tc.rule {
				t.Fatalf("rules = %s, want %s: %+v", ruleList(r), tc.rule, r.Findings)
			}
		})
	}
	t.Run("first-party under Acme", func(t *testing.T) {
		_, dir := registry(t)
		put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"InfoDiveLabs"`, `"Acme"`, 1))
		if r := check(t, dir, opts(t)); ruleList(r) != "publisher-origin" {
			t.Fatalf("%+v", r.Findings)
		}
	})
	t.Run("community under Acme passes", func(t *testing.T) {
		_, dir := registry(t)
		put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"InfoDiveLabs"`, `"Acme"`, 1))
		put(t, dir, "meta.json", `{"origin":"community","maintainers":["@a"],"security_contact":"a@b.c"}`)
		if r := check(t, dir, opts(t)); len(r.Findings) != 0 {
			t.Fatalf("%+v", r.Findings)
		}
	})
}

func TestHostAPIFloor(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"^1.0"`, `"^1.5"`, 1))
	r := check(t, dir, opts(t))
	if !strings.Contains(ruleList(r), "host-api") {
		t.Fatalf("%+v", r.Findings)
	}
}

type counter struct {
	mu    sync.Mutex
	calls [][]string
	envs  [][]string
}

func (c *counter) install(t *testing.T) {
	restore := plugincheck.SetRun(func(ctx context.Context, name string, args, env []string, dir string) ([]byte, []byte, error) {
		c.mu.Lock()
		c.calls = append(c.calls, append([]string{name}, args...))
		c.envs = append(c.envs, env)
		c.mu.Unlock()
		return plugincheck.DefaultRun(ctx, name, args, env, dir)
	})
	t.Cleanup(restore)
}

func TestStaticRunsNoTestsAndNoMatrix(t *testing.T) {
	_, dir := registry(t)
	m, err := manifest.DecodeSource([]byte(pluginJSON))
	if err != nil {
		t.Fatal(err)
	}
	identity, _ := m.IdentityJSON()
	var c counter
	t.Cleanup(plugincheck.SetRun(func(ctx context.Context, name string, args, env []string, d string) ([]byte, []byte, error) {
		c.mu.Lock()
		c.calls = append(c.calls, append([]string{name}, args...))
		c.mu.Unlock()
		if len(args) == 1 && args[0] == "manifest" {
			return identity, nil, nil
		}
		return nil, nil, nil
	}))
	o := opts(t)
	o.Static = true
	if r := check(t, dir, o); len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
	if len(c.calls) != 2 {
		t.Fatalf("static ran %d commands, want the embedded build and run: %v", len(c.calls), c.calls)
	}
	for _, call := range c.calls {
		line := strings.Join(call, " ")
		if strings.Contains(line, " test") || strings.Contains(line, "vet") || strings.Contains(line, "-trimpath") || strings.Contains(line, "mod ") {
			t.Fatalf("static ran %s", line)
		}
	}
	if len(c.calls) == 0 {
		t.Fatal("embedded manifest step ran nothing")
	}
}

func TestEnvIsClosed(t *testing.T) {
	for k, v := range map[string]string{"GOFLAGS": "-mod=mod", "GOPRIVATE": "*", "GONOSUMDB": "*", "GOWORK": "/x", "CGO_ENABLED": "1", "GOTOOLCHAIN": "go1.1", "GOENV": "/e"} {
		t.Setenv(k, v)
	}
	env := plugincheck.Env("1.27.5", "")
	have := map[string]int{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		have[k]++
		switch k {
		case "GOWORK":
			if v != "off" {
				t.Fatalf("%s", e)
			}
		case "GOFLAGS":
			if v != "-mod=readonly" {
				t.Fatalf("%s", e)
			}
		case "GOENV":
			if v != "off" {
				t.Fatalf("%s", e)
			}
		case "CGO_ENABLED":
			if v != "0" {
				t.Fatalf("%s", e)
			}
		case "GOTOOLCHAIN":
			if v != "go1.27.5" {
				t.Fatalf("%s", e)
			}
		case "PATH", "HOME", "TMPDIR", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY":
		default:
			t.Fatalf("env leaks %s", e)
		}
	}
	for _, k := range []string{"GOWORK", "GOFLAGS", "GOENV", "CGO_ENABLED", "GOTOOLCHAIN"} {
		if have[k] != 1 {
			t.Fatalf("%s appears %d times", k, have[k])
		}
	}
	if strings.Join(plugincheck.Env("", "/w/go.work"), " ") == "" || !strings.Contains(strings.Join(plugincheck.Env("", "/w/go.work"), " "), "GOWORK=/w/go.work") {
		t.Fatal("workspace not set")
	}
}

func TestChecksRunUnderTheClosedEnv(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOPRIVATE", "*")
	_, dir := registry(t)
	var c counter
	c.install(t)
	if r := check(t, dir, opts(t)); len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
	goCalls := 0
	for i, call := range c.calls {
		if call[0] != "go" {
			if len(c.envs[i]) != 0 {
				t.Fatalf("plugin binary got env %v", c.envs[i])
			}
			continue
		}
		goCalls++
		var flags, cgo int
		for _, e := range c.envs[i] {
			switch {
			case e == "GOFLAGS=-mod=readonly":
				flags++
			case e == "CGO_ENABLED=0":
				cgo++
			case strings.HasPrefix(e, "GOFLAGS="), strings.HasPrefix(e, "CGO_ENABLED="), strings.HasPrefix(e, "GOPRIVATE="):
				t.Fatalf("%v leaks %s", call, e)
			}
		}
		if flags != 1 || cgo != 1 {
			t.Fatalf("%v: env %v", call, c.envs[i])
		}
	}
	if goCalls < 7 {
		t.Fatalf("only %d go calls", goCalls)
	}
}

func TestOutsideRegistrySkips(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	put(t, dir, "plugin.json", pluginJSON)
	put(t, dir, "main.go", mainGo)
	put(t, dir, "go.mod", goMod(t, "demo", ""))
	put(t, dir, "README.md", "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n")
	m, err := manifest.DecodeSource([]byte(pluginJSON))
	if err != nil {
		t.Fatal(err)
	}
	identity, _ := m.IdentityJSON()
	t.Cleanup(plugincheck.SetRun(func(ctx context.Context, name string, args, env []string, dir string) ([]byte, []byte, error) {
		if len(args) == 1 && args[0] == "manifest" {
			return identity, nil, nil
		}
		return nil, nil, nil
	}))
	o := opts(t)
	o.Static = true
	r := check(t, dir, o)
	if len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
	skipped := strings.Join(r.Skipped, "\n")
	for _, want := range []string{"meta", "capabilities"} {
		if !strings.Contains(skipped, want) {
			t.Fatalf("skipped = %q", skipped)
		}
	}
}

func TestOutsideRegistryNonStaticSkips(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	put(t, dir, "plugin.json", pluginJSON)
	put(t, dir, "main.go", mainGo)
	put(t, dir, "go.mod", goMod(t, "demo", ""))
	put(t, dir, "README.md", "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n")
	r := check(t, dir, opts(t))
	if len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
	skipped := strings.Join(r.Skipped, "\n")
	for _, want := range []string{"module-path", "module-go", "meta", "capabilities"} {
		if !strings.Contains(skipped, want) {
			t.Fatalf("skipped = %q", skipped)
		}
	}
}

func TestFailedBumpLeavesNoOut(t *testing.T) {
	root, dir := registry(t)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-C", root}, args...)...).CombinedOutput()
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
	o.Base = base
	o.Out = t.TempDir()
	if r := check(t, dir, o); ruleList(r) != "bump" {
		t.Fatalf("%+v", r.Findings)
	}
	if _, err := os.Stat(filepath.Join(o.Out, "demo")); err == nil {
		t.Fatal("Out/demo left behind after a failed bump")
	}
}
