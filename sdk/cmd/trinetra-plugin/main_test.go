package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/pack"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

const pluginJSON = `{
  "schema": 1, "id": "demo", "name": "Demo", "version": "1.2.3", "publisher": "InfoDiveLabs",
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

const metaJSON = `{"origin": "first-party", "maintainers": ["Suraj-Tiwari"], "security_contact": "https://github.com/InfoDiveLabs/trinetra-plugins/security/advisories/new"}`

const readme = "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n"

func goVer(t *testing.T) string {
	t.Helper()
	v := strings.TrimPrefix(runtime.Version(), "go")
	if strings.Count(v, ".") != 2 || strings.ContainsAny(v, " -") {
		t.Skipf("toolchain %s is not a release", runtime.Version())
	}
	return v
}

func sdkRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(filepath.Dir(wd))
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

func goMod(t *testing.T, id string) string {
	return "module github.com/InfoDiveLabs/trinetra-plugins/plugins/" + id + "\n\ngo " + goVer(t) + "\n\nrequire " + sdkPath + " v0.1.0\n"
}

func writePlugin(t *testing.T, dir, id string) {
	t.Helper()
	put(t, dir, "plugin.json", strings.ReplaceAll(pluginJSON, `"demo"`, `"`+id+`"`))
	put(t, dir, "main.go", mainGo)
	put(t, dir, "go.mod", goMod(t, id))
	put(t, dir, "README.md", readme)
}

func registryWith(t *testing.T, pin string, ids ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, ".go-version", goVer(t)+"\n")
	put(t, root, ".sdk-tool-version", pin)
	if err := os.MkdirAll(filepath.Join(root, "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		writePlugin(t, filepath.Join(root, "plugins", id), id)
		put(t, root, "plugins/"+id+"/meta.json", metaJSON)
	}
	return root
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
}

type harness struct {
	execCalls  [][]string
	execEnv    [][]string
	execBin    []string
	execCode   int
	execErr    error
	buildCalls []string
	buildEnv   [][]string
	buildErr   error
	checked    []string
	checkFn    func(dir string, o plugincheck.Options) (plugincheck.Result, error)
}

func install(t *testing.T, version string) *harness {
	t.Helper()
	h := &harness{}
	oldExec, oldBuild, oldCheck, oldInfo := execTool, buildTool, checkDir, readBuildInfo
	t.Cleanup(func() { execTool, buildTool, checkDir, readBuildInfo = oldExec, oldBuild, oldCheck, oldInfo })
	execTool = func(bin string, args, env []string) (int, error) {
		h.execBin = append(h.execBin, bin)
		h.execCalls = append(h.execCalls, args)
		h.execEnv = append(h.execEnv, env)
		return h.execCode, h.execErr
	}
	buildTool = func(binDir, pkg string, env []string, stderr io.Writer) error {
		h.buildCalls = append(h.buildCalls, pkg)
		h.buildEnv = append(h.buildEnv, env)
		if h.buildErr == nil {
			if st, err := os.Stat(binDir); err != nil || st.Mode().Perm() != 0o700 {
				return errors.New("output directory is not private")
			}
		}
		if h.buildErr != nil {
			fmt.Fprintln(stderr, "go: module lookup failed")
		}
		return h.buildErr
	}
	checkDir = func(dir string, o plugincheck.Options) (plugincheck.Result, error) {
		h.checked = append(h.checked, dir)
		if h.checkFn != nil {
			return h.checkFn(dir, o)
		}
		return plugincheck.Result{ID: filepath.Base(dir)}, nil
	}
	readBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: version}}, true
	}
	t.Setenv("TRINETRA_PLUGIN_REEXEC", "")
	return h
}

func do(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	code := run(args, &so, &se)
	return code, so.String(), se.String()
}

func TestPinGrammar(t *testing.T) {
	h := install(t, "v0.9.0")
	good := registryWith(t, "v0.1.0\n", "demo")
	if p, err := pinned(good); err != nil || p != "v0.1.0" {
		t.Fatalf("%q %v", p, err)
	}
	for _, bad := range []string{"latest\n", "v0.1\n", "v0.1.0-0.20260101000000-abcdef123456\n", "v0.1.0 -exec\n", "../x\n", "v0.1.0\nv9.9.9\n", "", "\n", "v01.0.0\n", "v0.1.0\r\n", "v0.1.0\n\n", " v0.1.0\n"} {
		root := registryWith(t, bad, "demo")
		if p, err := pinned(root); err == nil {
			t.Fatalf("%q accepted as %q", bad, p)
		}
		chdir(t, filepath.Join(root, "plugins", "demo"))
		code, _, _ := do("check")
		if code != 2 || len(h.execCalls) != 0 || len(h.buildCalls) != 0 || len(h.checked) != 0 {
			t.Fatalf("%q: code %d, exec %v, build %v, checked %v", bad, code, h.execCalls, h.buildCalls, h.checked)
		}
	}
}

func TestReexecFailureDoesNotFallBack(t *testing.T) {
	for _, stage := range []string{"build", "exec"} {
		h := install(t, "v0.9.0")
		if stage == "build" {
			h.buildErr = os.ErrNotExist
		} else {
			h.execErr = os.ErrNotExist
		}
		root := registryWith(t, "v0.1.0\n", "demo")
		chdir(t, filepath.Join(root, "plugins", "demo"))
		code, _, stderr := do("check")
		first, _, _ := strings.Cut(stderr, "\n")
		if code != 2 || first != "cannot run the registry's pinned tool v0.1.0" || len(h.checked) != 0 {
			t.Fatalf("%s: %d %q %v", stage, code, stderr, h.checked)
		}
		if stage == "build" && (!strings.Contains(stderr, "module lookup failed") || len(h.execCalls) != 0) {
			t.Fatalf("%q %v", stderr, h.execCalls)
		}
	}
}

func TestReexecPassesArgsAndStatus(t *testing.T) {
	h := install(t, "v0.9.0")
	h.execCode = 3
	root := registryWith(t, "v0.1.0\n", "demo")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	t.Setenv("GONOSUMDB", "x")
	t.Setenv("GOPRIVATE", "x")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOWORK", "/evil/go.work")
	code, _, _ := do("check", "--all", "--sdk-dir", "/x")
	if code != 3 || len(h.checked) != 0 || len(h.execCalls) != 1 {
		t.Fatalf("%d %v %v", code, h.checked, h.execCalls)
	}
	want := []string{"check", "--all", "--sdk-dir", "/x"}
	if strings.Join(h.execCalls[0], "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("%q", h.execCalls[0])
	}
	if len(h.buildCalls) != 1 || h.buildCalls[0] != "github.com/InfoDiveLabs/trinetra/sdk/cmd/trinetra-plugin@v0.1.0" || filepath.Base(h.execBin[0]) != "trinetra-plugin" {
		t.Fatalf("%v %v", h.buildCalls, h.execBin)
	}
	env := strings.Join(append(append([]string{}, h.execEnv[0]...), h.buildEnv[0]...), "\n")
	for _, bad := range []string{"GONOSUMDB", "GOPRIVATE", "GOSUMDB", "GONOPROXY", "GOINSECURE", "GONOSUMCHECK", "-mod=mod", "/evil"} {
		if strings.Contains(env, bad) {
			t.Fatalf("env leaks %s: %q", bad, env)
		}
	}
	for _, need := range []string{"\nGOFLAGS=\n", "GOENV=off", "GOWORK=off"} {
		if !strings.Contains("\n"+env+"\n", need) {
			t.Fatalf("env lacks %s: %q", need, env)
		}
	}
}

func TestReexecNotForMatchingVersionOrVersionCmd(t *testing.T) {
	h := install(t, "v0.1.0")
	root := registryWith(t, "v0.1.0\n", "demo")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	if code, _, _ := do("check"); code != 0 || len(h.execCalls) != 0 || len(h.checked) != 1 {
		t.Fatalf("%d %v %v", code, h.execCalls, h.checked)
	}
	readBuildInfo = func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: "v0.9.0"}}, true }
	code, out, _ := do("version")
	if code != 0 || len(h.execCalls) != 0 || out != "trinetra-plugin v0.9.0 host_api 1.3\n" {
		t.Fatalf("%d %q %v", code, out, h.execCalls)
	}
}

func TestReexecLoopIsRefused(t *testing.T) {
	h := install(t, "v0.9.0")
	t.Setenv("TRINETRA_PLUGIN_REEXEC", "1")
	root := registryWith(t, "v0.1.0\n", "demo")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	if code, _, _ := do("check"); code != 2 || len(h.execCalls) != 0 || len(h.buildCalls) != 0 || len(h.checked) != 0 {
		t.Fatalf("%d %v", code, h.execCalls)
	}
}

func TestDevelNeverReexecs(t *testing.T) {
	for _, v := range []string{"", "(devel)", "v0.1.1-0.20260101000000-abcdef123456", "v0.2.0+dirty", "v0.1.0+dirty", "v0.2.0-rc.1", "v0.1.1-0.20260101000000-abcdef123456+dirty"} {
		h := install(t, v)
		root := registryWith(t, "v0.1.0\n", "demo")
		chdir(t, filepath.Join(root, "plugins", "demo"))
		code, _, stderr := do("check")
		if code != 0 || len(h.execCalls) != 0 || len(h.buildCalls) != 0 || len(h.checked) != 1 || !strings.Contains(stderr, "note: development build; the registry runs v0.1.0") {
			t.Fatalf("%q: %d %q %v", v, code, stderr, h.execCalls)
		}
	}
}

func TestCheckOutsideRegistry(t *testing.T) {
	h := install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	h.checkFn = func(string, plugincheck.Options) (plugincheck.Result, error) {
		return plugincheck.Result{ID: "demo", Skipped: []string{"meta: no .sdk-tool-version above x", "capabilities: no .sdk-tool-version above x"}}, nil
	}
	code, out, stderr := do("check", dir)
	if code != 0 || out != "" || !strings.Contains(stderr, "meta: no .sdk-tool-version") || !strings.Contains(stderr, "capabilities:") {
		t.Fatalf("%d %q %q", code, out, stderr)
	}
}

func TestSkippedInsideRegistryFails(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "demo")
	h.checkFn = func(string, plugincheck.Options) (plugincheck.Result, error) {
		return plugincheck.Result{ID: "demo", Skipped: []string{"bump: elsewhere"}}, nil
	}
	chdir(t, root)
	code, out, _ := do("check", "demo")
	if code != 1 || !strings.Contains(out, "demo: skipped: bump: elsewhere") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestFindingLines(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "demo")
	h.checkFn = func(string, plugincheck.Options) (plugincheck.Result, error) {
		return plugincheck.Result{ID: "demo", Findings: []plugincheck.Finding{{Rule: "vet", Msg: "boom"}}}, nil
	}
	chdir(t, root)
	code, out, _ := do("check", "demo")
	if code != 1 || out != "demo: vet: boom\n" {
		t.Fatalf("%d %q", code, out)
	}
}

func TestUsage(t *testing.T) {
	install(t, "")
	for _, args := range [][]string{{}, {"nope"}, {"check", "--changed"}, {"check", "--bogus"}, {"check", "--all"}} {
		if code, _, _ := do(args...); code != 2 {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

func TestPinMayNotGoDown(t *testing.T) {
	h := install(t, "v0.9.0")
	root := registryWith(t, "v0.2.0\n", "demo")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	put(t, root, ".sdk-tool-version", "v0.1.0\n")
	chdir(t, root)
	code, out, _ := do("check", "--base", "HEAD", "demo")
	if code != 1 || !strings.Contains(out, "registry: pin: .sdk-tool-version may not go down (v0.2.0 to v0.1.0)\n") {
		t.Fatalf("%d %q", code, out)
	}
	if len(h.checked) != 0 || len(h.buildCalls) != 0 || len(h.execCalls) != 0 {
		t.Fatalf("ran: %v %v %v", h.checked, h.buildCalls, h.execCalls)
	}
	readBuildInfo = func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: "v0.3.0"}}, true }
	put(t, root, ".sdk-tool-version", "v0.3.0\n")
	if code, out, _ := do("check", "--base", "HEAD", "demo"); code != 0 {
		t.Fatalf("%d %q", code, out)
	}
}

func TestPinCheckFailsClosed(t *testing.T) {
	h := install(t, "v0.3.0")
	root := registryWith(t, "latest\n", "demo")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	put(t, root, ".sdk-tool-version", "v0.3.0\n")
	chdir(t, root)
	if code, out, errOut := do("check", "--base", "HEAD", "demo"); code != 1 || len(h.checked) != 0 {
		t.Fatalf("bad base pin: %d %q %q", code, out, errOut)
	}
	if _, _, err := pinCheck(root, "0000000000000000000000000000000000000000"); err == nil {
		t.Fatal("unreadable base accepted")
	}
	git(t, root, "rm", "-q", "--cached", ".sdk-tool-version")
	git(t, root, "commit", "-q", "-m", "no pin")
	if code, out, errOut := do("check", "--base", "HEAD", "demo"); code != 0 {
		t.Fatalf("base without a pin must pass: %d %q %q", code, out, errOut)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func TestChangedPicksPlugins(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta", "gamma")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	chdir(t, root)
	put(t, root, "plugins/beta/main.go", mainGo+"\n// changed\n")
	if code, out, errOut := do("check", "--changed", "--base", "HEAD"); code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if len(h.checked) != 1 || filepath.Base(h.checked[0]) != "beta" {
		t.Fatalf("%v", h.checked)
	}
	h.checked = nil
	put(t, root, ".go-version", goVer(t)+"\n\n")
	if code, _, _ := do("check", "--changed", "--base", "HEAD"); code != 0 || len(h.checked) != 3 {
		t.Fatalf("%d %v", code, h.checked)
	}
	h.checked = nil
	if code, _, _ := do("check", "--all"); code != 0 || len(h.checked) != 3 {
		t.Fatalf("%d %v", code, h.checked)
	}
}

func TestBareIDResolves(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta")
	chdir(t, root)
	if code, _, _ := do("check", "beta", "plugins/alpha"); code != 0 {
		t.Fatalf("%d", code)
	}
	if len(h.checked) != 2 || h.checked[0] != filepath.Join(root, "plugins", "beta") || h.checked[1] != filepath.Join(root, "plugins", "alpha") {
		t.Fatalf("%v", h.checked)
	}
}

func fakeOutput(t *testing.T, out, id string) {
	t.Helper()
	dst := filepath.Join(out, id)
	put(t, dst, "plugin.json", strings.ReplaceAll(pluginJSON, `"demo"`, `"`+id+`"`))
	put(t, dst, "bin/linux-amd64/trinetra-plugin-"+id, "binary-"+id)
	if _, err := pack.FillHashes(dst, "plugin.json"); err != nil {
		t.Fatal(err)
	}
}

func TestOutTakesOnePlugin(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta")
	out := filepath.Join(t.TempDir(), "out")
	chdir(t, root)
	for _, args := range [][]string{{"--all"}, {"alpha", "beta"}} {
		code, _, stderr := do(append([]string{"check", "--out", out}, args...)...)
		if code != 2 || !strings.Contains(stderr, "--out takes one plugin; run one job per plugin") || len(h.checked) != 0 {
			t.Fatalf("%v: %d %q", args, code, stderr)
		}
	}
}

func TestOutIsClearedAndVerified(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta")
	out := filepath.Join(t.TempDir(), "out")
	put(t, out, "alpha/stale", "x")
	put(t, out, "keep/file", "x")
	h.checkFn = func(dir string, o plugincheck.Options) (plugincheck.Result, error) {
		if _, err := os.Stat(filepath.Join(out, "alpha", "stale")); err == nil {
			t.Error("stale output survived")
		}
		fakeOutput(t, o.Out, "alpha")
		return plugincheck.Result{ID: "alpha"}, nil
	}
	chdir(t, root)
	if code, stdout, _ := do("check", "alpha", "--out", out); code != 0 {
		t.Fatalf("%d %q", code, stdout)
	}
	if _, err := os.Stat(filepath.Join(out, "alpha", "plugin.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "keep", "file")); err != nil {
		t.Fatal("unrelated output removed")
	}
}

func TestOutRemovedWhenSkipFails(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha")
	out := filepath.Join(t.TempDir(), "out")
	h.checkFn = func(dir string, o plugincheck.Options) (plugincheck.Result, error) {
		fakeOutput(t, o.Out, "alpha")
		return plugincheck.Result{ID: "alpha", Skipped: []string{"bump: x"}}, nil
	}
	chdir(t, root)
	if code, _, _ := do("check", "alpha", "--out", out); code != 1 {
		t.Fatalf("%d", code)
	}
	if _, err := os.Stat(filepath.Join(out, "alpha")); err == nil {
		t.Fatal("output kept after a failed run")
	}
}

func TestReverifyCatchesTamperingAndModes(t *testing.T) {
	out := t.TempDir()
	fakeOutput(t, out, "alpha")
	dir := filepath.Join(out, "alpha")
	dg, err := treeDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := publishedOut{id: "alpha", dir: dir, digest: dg}
	if err := reverify(p); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin", "linux-amd64", "trinetra-plugin-alpha")
	if err := os.Chmod(bin, 0o4755); err != nil {
		t.Fatal(err)
	}
	if err := reverify(p); err == nil {
		t.Fatal("mode change not caught")
	}
	os.Chmod(bin, 0o644)
	if err := os.WriteFile(bin, []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reverify(p); err == nil {
		t.Fatal("content change not caught")
	}
}

func TestSDKDirWritesNothingInPlugin(t *testing.T) {
	goVer(t)
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	before := snapshot(t, dir)
	oldInfo := readBuildInfo
	t.Cleanup(func() { readBuildInfo = oldInfo })
	code, out, stderr := do("check", "--sdk-dir", sdkRoot(t), dir)
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, stderr)
	}
	if !strings.Contains(stderr, "note: checked against a local SDK at ") || !strings.Contains(stderr, "; this is not what the registry will run") {
		t.Fatalf("%q", stderr)
	}
	if after := snapshot(t, dir); after != before {
		t.Fatalf("plugin directory changed:\n%s\n---\n%s", before, after)
	}
}

func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		b.WriteString(rel + "\n")
		if err == nil && d.Type().IsRegular() {
			data, _ := os.ReadFile(p)
			b.WriteString(string(data) + "\n")
		}
		return nil
	})
	return b.String()
}

func TestBuildAndPackageName(t *testing.T) {
	goVer(t)
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	code, out, stderr := do("build", "--sdk-dir", sdkRoot(t), "--matrix", dir)
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, stderr)
	}
	for _, a := range []string{"amd64", "arm64", "arm"} {
		if _, err := os.Stat(filepath.Join(dir, "dist", "demo", "bin", "linux-"+a, "trinetra-plugin-demo")); err != nil {
			t.Fatal(err)
		}
	}
	code, out, stderr = do("package", "--os", "linux", "--arch", "arm64", dir)
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, stderr)
	}
	want := filepath.Join(dir, "dist", "demo-1.2.3-linux-arm64.tgz")
	if _, err := os.Stat(want); err != nil || !strings.Contains(out, want) {
		t.Fatalf("%v %q", err, out)
	}
}

func TestTestSubcommand(t *testing.T) {
	goVer(t)
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	put(t, dir, "main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n")
	code, out, stderr := do("test", "--sdk-dir", sdkRoot(t), dir, "--", "-run", "TestX")
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, stderr)
	}
	put(t, dir, "main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { t.Fatal(\"no\") }\n")
	if code, _, _ := do("test", "--sdk-dir", sdkRoot(t), dir); code != 1 {
		t.Fatalf("%d", code)
	}
}

var _ = context.Background

func TestBuildToolRealFetchFailureIsALookup(t *testing.T) {
	goVer(t)
	env := append(reexecEnv(), "GOPROXY=off", "GOMODCACHE="+t.TempDir(), "GOFLAGS=")
	var buf bytes.Buffer
	dir := t.TempDir()
	err := buildTool(dir, toolPackage+"@v0.1.0", env, &buf)
	if err == nil {
		t.Fatal("fetched with GOPROXY=off")
	}
	low := strings.ToLower(buf.String())
	if !strings.Contains(low, "goproxy=off") && !strings.Contains(low, "module lookup disabled") {
		t.Fatalf("not a module lookup failure: %q", buf.String())
	}
	for _, bad := range []string{"can only be used", "not allowed", "invalid"} {
		if strings.Contains(low, bad) {
			t.Fatalf("path@version refused: %q", buf.String())
		}
	}
}

func TestToolFetchEnvPassesProxyVars(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://p:1")
	t.Setenv("SSL_CERT_FILE", "/c.pem")
	t.Setenv("GOSUMDB", "off")
	env := strings.Join(reexecEnv(), "\n")
	if !strings.Contains(env, "HTTPS_PROXY=http://p:1") || !strings.Contains(env, "SSL_CERT_FILE=/c.pem") || strings.Contains(env, "GOSUMDB") {
		t.Fatalf("%q", env)
	}
}

func TestGateRootIsCheckRoot(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "demo")
	put(t, root, "plugins/demo/.sdk-tool-version", "v9.9.9\n")
	put(t, root, "plugins/demo/.go-version", "1.0.0\n")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	code, out, stderr := do("check")
	if !strings.Contains(stderr, "the registry runs v0.1.0") || strings.Contains(stderr, "v9.9.9") {
		t.Fatalf("%q", stderr)
	}
	if code != 1 || !strings.Contains(out, "registry: nested-config: plugins/demo/.sdk-tool-version") || !strings.Contains(out, "plugins/demo/.go-version") {
		t.Fatalf("%d %q", code, out)
	}
	if len(h.checked) != 1 || h.checked[0] != filepath.Join(root, "plugins", "demo") {
		t.Fatalf("%v", h.checked)
	}
}

func TestPluginsEntriesMustBeDirectories(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	if err := os.Symlink("alpha", filepath.Join(root, "plugins", "evil")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "plugins/notes.txt", "x")
	if err := os.Symlink("alpha", filepath.Join(root, "plugins", "_link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "plugins", "_template"), 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, root)
	for _, args := range [][]string{{"--all"}, {"--changed", "--base", "HEAD"}} {
		code, out, _ := do(append([]string{"check"}, args...)...)
		for _, want := range []string{"registry: plugins-entry: plugins/evil", "plugins/notes.txt", "plugins/_link"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%v: missing %q in %q", args, want, out)
			}
		}
		if strings.Contains(out, "_template") || code != 1 {
			t.Fatalf("%v: %d %q", args, code, out)
		}
	}
	ids, all, err := plugincheck.Changed(root, git(t, root, "rev-parse", "HEAD")[:40])
	if err != nil || !all || len(ids) != 0 {
		t.Fatalf("%v %v %v", ids, all, err)
	}
	if code, _, stderr := do("check", "evil"); code != 2 || !strings.Contains(stderr, "plain directory") {
		t.Fatalf("%d %q", code, stderr)
	}
	_ = h
}

func TestPathOutsideCheckoutIsRefused(t *testing.T) {
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha")
	outside := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, outside, "demo")
	chdir(t, root)
	code, _, stderr := do("check", outside)
	if code != 2 || !strings.Contains(stderr, "outside the registry checkout") || len(h.checked) != 0 {
		t.Fatalf("%d %q %v", code, stderr, h.checked)
	}
	chdir(t, filepath.Dir(outside))
	if code, _, _ := do("check", outside); code != 0 {
		t.Fatalf("outside mode from outside: %d", code)
	}
}

func TestDoubleDashEndsFlags(t *testing.T) {
	flags := newFlags("x")
	all := flags.Bool("all", false, "")
	pos, err := parseFlags(flags, []string{"a", "--", "--all", "-x"})
	if err != nil || *all || strings.Join(pos, ",") != "a,--all,-x" {
		t.Fatalf("%v %v %v", pos, *all, err)
	}
}

func TestBuildRefusesDistSymlinkAndIDMismatch(t *testing.T) {
	goVer(t)
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "dist")); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := do("build", dir); code != 1 || !strings.Contains(stderr, "dist") {
		t.Fatalf("%d %q", code, stderr)
	}
	os.Remove(filepath.Join(dir, "dist"))
	other := filepath.Join(t.TempDir(), "other")
	writePlugin(t, other, "demo")
	if code, _, stderr := do("build", other); code != 1 || !strings.Contains(stderr, "directory name") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestPackageRefusesMismatchedBuild(t *testing.T) {
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	fakeOutput(t, filepath.Join(dir, "dist"), "demo")
	if code, out, stderr := do("package", "--os", "linux", "--arch", "amd64", dir); code != 0 {
		t.Fatalf("%d %q %q", code, out, stderr)
	}
	put(t, dir, "dist/demo/bin/linux-arm64/trinetra-plugin-demo", "unlisted")
	if code, _, stderr := do("package", "--os", "linux", "--arch", "amd64", dir); code != 1 || !strings.Contains(stderr, "linux-arm64") {
		t.Fatalf("%d %q", code, stderr)
	}
	os.RemoveAll(filepath.Join(dir, "dist", "demo", "bin", "linux-arm64"))
	put(t, dir, "dist/demo/bin/linux-amd64/trinetra-plugin-demo", "tampered")
	if code, _, _ := do("package", "--os", "linux", "--arch", "amd64", dir); code != 1 {
		t.Fatalf("%d", code)
	}
}

func TestAllowedPluginsFiles(t *testing.T) {
	install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/.DS_Store", "x")
	put(t, root, "plugins/README.md", "x")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	sha := git(t, root, "rev-parse", "HEAD")[:40]
	put(t, root, "plugins/README.md", "changed")
	if ids, all, err := plugincheck.Changed(root, sha); err != nil || all || len(ids) != 0 {
		t.Fatalf("%v %v %v", ids, all, err)
	}
	chdir(t, root)
	if code, out, _ := do("check", "--all"); code != 0 || strings.Contains(out, "plugins-entry") {
		t.Fatalf("%d %q", code, out)
	}
	os.Remove(filepath.Join(root, "plugins", "README.md"))
	if err := os.Symlink("alpha", filepath.Join(root, "plugins", "README.md")); err != nil {
		t.Fatal(err)
	}
	if _, all, _ := plugincheck.Changed(root, sha); !all {
		t.Fatal("symlink README.md accepted by Changed")
	}
	if code, out, _ := do("check", "--all"); code != 1 || !strings.Contains(out, "plugins/README.md") {
		t.Fatalf("%d %q", code, out)
	}
}
