package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func noTidy(t *testing.T) {
	t.Helper()
	old := tidyCmd
	t.Cleanup(func() { tidyCmd = old })
	tidyCmd = func(dir string, stderr *bytes.Buffer) error { return nil }
}

const ownersMarkers = "# BEGIN generated from plugins/*/meta.json\n# END generated\n"

func putOwners(t *testing.T, root string) {
	t.Helper()
	put(t, root, ".github/CODEOWNERS", ownersMarkers)
}

func TestNewThenCheck(t *testing.T) {
	goVer(t)
	sdk := sdkRoot(t)
	noTidy(t)
	root := registryWith(t, "v0.1.0\n")
	putOwners(t, root)
	chdir(t, root)
	if code, out, se := do("new", "diskwatch", "--sdk-version", "v0.1.0", "--maintainer", "octocat"); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
	for _, f := range []string{"go.mod", "plugin.json", "main.go", "main_test.go", "README.md", "meta.json"} {
		if _, err := os.Stat(filepath.Join(root, "plugins", "diskwatch", f)); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, se := do("codeowners", "--check"); code != 0 {
		t.Fatal(se)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS")); !strings.Contains(string(b), "/plugins/diskwatch/ @octocat\n") {
		t.Fatalf("%q", b)
	}
	code, out, se := do("check", "--sdk-dir", sdk, "diskwatch")
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
}

func TestNewPlaceholderLeavesOwnersAndFailsCheck(t *testing.T) {
	goVer(t)
	sdk := sdkRoot(t)
	noTidy(t)
	root := registryWith(t, "v0.1.0\n")
	putOwners(t, root)
	chdir(t, root)
	code, out, se := do("new", "diskwatch", "--sdk-version", "v0.1.0")
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS")); string(b) != ownersMarkers {
		t.Fatalf("CODEOWNERS changed: %q", b)
	}
	if !strings.Contains(se, "note: set a real maintainer in meta.json, then run trinetra-plugin codeowners, before opening a pull request") {
		t.Fatalf("%q", se)
	}
	code, out, se = do("check", "--sdk-dir", sdk, "diskwatch")
	if code != 1 || !strings.Contains(out, "diskwatch: meta: maintainer is still the placeholder") {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
}

func TestNewOwnersFailureKeepsFiles(t *testing.T) {
	old := tidyCmd
	t.Cleanup(func() { tidyCmd = old })
	tidied := 0
	tidyCmd = func(dir string, stderr *bytes.Buffer) error { tidied++; return nil }
	root := registryWith(t, "v0.1.0\n")
	chdir(t, root)
	code, _, se := do("new", "diskwatch", "--sdk-version", "v0.1.0", "--maintainer", "octocat")
	if code != 1 || !strings.Contains(se, "was not regenerated") {
		t.Fatalf("%d %q", code, se)
	}
	if tidied != 1 {
		t.Fatalf("tidy ran %d times", tidied)
	}
	if _, err := os.Stat(filepath.Join(root, "plugins", "diskwatch", "plugin.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".github", "CODEOWNERS")); !os.IsNotExist(err) {
		t.Fatalf("CODEOWNERS created: %v", err)
	}
}

func TestCodeownersRefusesBadShape(t *testing.T) {
	const b, e = "# BEGIN generated from plugins/*/meta.json", "# END generated"
	for _, c := range []struct{ name, body, msg string }{
		{"begin not whole line", "* @core\nx " + b + "\n" + e + "\n", "whole line"},
		{"end not whole line", "* @core\n" + b + "\n" + e + " here\n", "whole line"},
		{"begin twice", "* @core\n" + b + "\n" + b + "\n" + e + "\n", "exactly once"},
		{"end twice", "* @core\n" + b + "\n" + e + "\n" + e + "\n", "exactly once"},
		{"end before begin", "* @core\n" + e + "\n" + b + "\n", "before"},
		{"tail before begin", "* @core\n/capabilities/ @core\n" + b + "\n" + e + "\n", "before the generated block"},
		{"two heads", "* @core\n* @other\n" + b + "\n" + e + "\n", "before the generated block"},
		{"crlf", "* @core\r\n" + b + "\r\n" + e + "\r\n", "whole line"},
	} {
		root := registryWith(t, "v0.1.0\n", "alpha")
		put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
		put(t, root, ".github/CODEOWNERS", c.body)
		chdir(t, root)
		code, _, se := do("codeowners")
		if code != 1 || !strings.Contains(se, c.msg) {
			t.Fatalf("%s: %d %q", c.name, code, se)
		}
		if got, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS")); string(got) != c.body {
			t.Fatalf("%s: file changed: %q", c.name, got)
		}
	}
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	put(t, root, ".github/CODEOWNERS", "# owners\n\n* @core\n# note\n"+b+"\n"+e+"\n/capabilities/ @core\n")
	chdir(t, root)
	if code, _, se := do("codeowners"); code != 0 {
		t.Fatal(se)
	}
	if got, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS")); string(got) != "# owners\n\n* @core\n# note\n"+b+"\n/plugins/alpha/ @ann\n"+e+"\n/capabilities/ @core\n" {
		t.Fatalf("%q", got)
	}
}

func TestCodeownersRefusesSymlinkedGithubDir(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	outside := t.TempDir()
	put(t, outside, "CODEOWNERS", codeownersHead)
	if err := os.Symlink(outside, filepath.Join(root, ".github")); err != nil {
		t.Skip(err)
	}
	chdir(t, root)
	if code, _, se := do("codeowners"); code != 1 || !strings.Contains(se, ".github") {
		t.Fatalf("%d %q", code, se)
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "CODEOWNERS")); string(got) != codeownersHead {
		t.Fatal("symlinked .github written")
	}
}

func TestNewOutsideRegistryThenCheck(t *testing.T) {
	if goVer(t) != defaultGo {
		t.Skip("toolchain is not " + defaultGo)
	}
	sdk := sdkRoot(t)
	noTidy(t)
	chdir(t, t.TempDir())
	if code, out, se := do("new", "diskwatch", "--sdk-version", "v0.1.0"); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
	code, out, se := do("check", "--sdk-dir", sdk, "diskwatch")
	if code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
	if !strings.Contains(se, "skipped") {
		t.Fatalf("no skip notes: %q", se)
	}
}

func TestNewRefuses(t *testing.T) {
	noTidy(t)
	root := registryWith(t, "v0.1.0\n", "demo")
	chdir(t, root)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"existing", []string{"new", "demo", "--sdk-version", "v0.1.0"}},
		{"bad id", []string{"new", "Bad_ID", "--sdk-version", "v0.1.0"}},
		{"traversal", []string{"new", "../x", "--sdk-version", "v0.1.0"}},
		{"no id", []string{"new", "--sdk-version", "v0.1.0"}},
		{"bad version", []string{"new", "fresh", "--sdk-version", "latest"}},
		{"differs from the pin", []string{"new", "fresh", "--sdk-version", "v0.2.0"}},
	} {
		before := snapshot(t, filepath.Join(root, "plugins"))
		if code, _, _ := do(c.args...); code == 0 {
			t.Errorf("%s: accepted", c.name)
		}
		if snapshot(t, filepath.Join(root, "plugins")) != before {
			t.Errorf("%s: wrote files", c.name)
		}
	}
}

func TestNewUsesSelfVersionAndFlags(t *testing.T) {
	noTidy(t)
	install(t, "v0.3.2")
	chdir(t, t.TempDir())
	if code, out, se := do("new", "hello-world", "--publisher", `Ann "A" <a@b>`, "--maintainer", "ann"); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, se)
	}
	gm, _ := os.ReadFile("hello-world/go.mod")
	if !strings.Contains(string(gm), sdkPath+" v0.3.2\n") || !strings.Contains(string(gm), "\ngo "+defaultGo+"\n") {
		t.Fatalf("%s", gm)
	}
	var pj struct{ ID, Name, Publisher string }
	b, _ := os.ReadFile("hello-world/plugin.json")
	if err := json.Unmarshal(b, &pj); err != nil || pj.Publisher != `Ann "A" <a@b>` || pj.Name != "Hello World" {
		t.Fatalf("%v %+v", err, pj)
	}
	mj, _ := os.ReadFile("hello-world/meta.json")
	if string(mj) != `{"origin": "community", "maintainers": ["ann"], "security_contact": "https://github.com/InfoDiveLabs/trinetra-plugins/security/advisories/new"}`+"\n" {
		t.Fatalf("%s", mj)
	}
	mt, _ := os.ReadFile("hello-world/main_test.go")
	if !strings.Contains(string(mt), "pluginsdktest.Check(t)") {
		t.Fatal("main_test.go does not call Check")
	}
}

func TestNewDefaults(t *testing.T) {
	noTidy(t)
	chdir(t, t.TempDir())
	if code, _, se := do("new", "demo", "--sdk-version", "v0.1.0"); code != 0 {
		t.Fatal(se)
	}
	mj, _ := os.ReadFile("demo/meta.json")
	if !strings.Contains(string(mj), `"your-github-login"`) {
		t.Fatalf("%s", mj)
	}
	pj, _ := os.ReadFile("demo/plugin.json")
	if !strings.Contains(string(pj), `"publisher": "Your Name"`) {
		t.Fatalf("%s", pj)
	}
}

func TestNewGoVersionFromRegistry(t *testing.T) {
	noTidy(t)
	root := registryWith(t, "v0.1.0\n")
	put(t, root, ".go-version", "1.99.1\n")
	chdir(t, root)
	if code, _, se := do("new", "demo", "--sdk-version", "v0.1.0"); code != 0 {
		t.Fatal(se)
	}
	gm, _ := os.ReadFile(filepath.Join(root, "plugins", "demo", "go.mod"))
	if !strings.Contains(string(gm), "\ngo 1.99.1\n") {
		t.Fatalf("%s", gm)
	}
}

func TestNewTidyFailureKeepsFiles(t *testing.T) {
	old := tidyCmd
	t.Cleanup(func() { tidyCmd = old })
	tidyCmd = func(dir string, stderr *bytes.Buffer) error {
		stderr.WriteString("no such module")
		return os.ErrInvalid
	}
	chdir(t, t.TempDir())
	code, _, se := do("new", "demo", "--sdk-version", "v0.1.0")
	if code != 1 || !strings.Contains(se, "go mod tidy failed") {
		t.Fatalf("%d %q", code, se)
	}
	if _, err := os.Stat("demo/plugin.json"); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultGoMatchesGoMod(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(sdkRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go ([0-9.]+)$`).FindSubmatch(b)
	if m == nil || string(m[1]) != defaultGo {
		t.Fatalf("defaultGo %s, go.mod %s", defaultGo, b)
	}
}

func TestFmtWritesPermissionsBlock(t *testing.T) {
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"permissions": []`, `"permissions": ["metrics.read"]`, 1))
	if code, _, se := do("fmt", dir); code != 0 {
		t.Fatal(se)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	if !strings.Contains(string(b), "metrics.read") {
		t.Fatalf("%s", b)
	}
	first := string(b)
	do("fmt", dir)
	if b2, _ := os.ReadFile(filepath.Join(dir, "README.md")); string(b2) != first {
		t.Fatal("fmt is not idempotent")
	}
}

func TestBumpKeepsBytes(t *testing.T) {
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	const src = "{\n  \"x\": {\"version\": \"9.9.9\"},\n  \"schema\":1,\"id\":\"demo\",\n  \"version\" :   \"1.2.3\" ,\n\t\"name\": \"A\\u00e9\"\n}\n"
	put(t, dir, "plugin.json", src)
	if code, out, se := do("bump", dir); code != 0 {
		t.Fatalf("%d %s %s", code, out, se)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if string(got) != strings.Replace(src, `"1.2.3"`, `"1.2.4"`, 1) {
		t.Fatalf("%q", got)
	}
}

func TestBumpMinorMajor(t *testing.T) {
	install(t, "")
	for _, c := range []struct{ flag, want string }{{"--minor", "1.3.0"}, {"--major", "2.0.0"}, {"", "1.2.4"}} {
		dir := filepath.Join(t.TempDir(), "demo")
		writePlugin(t, dir, "demo")
		args := []string{"bump", dir}
		if c.flag != "" {
			args = []string{"bump", c.flag, dir}
		}
		if code, _, se := do(args...); code != 0 {
			t.Fatal(se)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
		if !strings.Contains(string(b), `"version": "`+c.want+`"`) {
			t.Fatalf("%s: %s", c.flag, b)
		}
	}
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	if code, _, _ := do("bump", "--minor", "--major", dir); code == 0 {
		t.Fatal("both flags accepted")
	}
	put(t, dir, "plugin.json", strings.Replace(pluginJSON, "1.2.3", "1.2.3-beta.1", 1))
	if code, _, _ := do("bump", dir); code == 0 {
		t.Fatal("prerelease accepted")
	}
	put(t, dir, "plugin.json", `{"id": "demo"}`)
	if code, _, _ := do("bump", dir); code == 0 {
		t.Fatal("missing version accepted")
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestBumpAll(t *testing.T) {
	install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta", "gamma")
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "base")
	gitIn(t, root, "checkout", "-q", "-b", "work")
	put(t, root, "plugins/alpha/main.go", mainGo+"\n// changed\n")
	put(t, root, "plugins/gamma/plugin.json", strings.ReplaceAll(strings.Replace(pluginJSON, "1.2.3", "1.3.0", 1), `"demo"`, `"gamma"`))
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "change")
	chdir(t, root)
	code, out, se := do("bump", "--all", "--base", "main")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, se)
	}
	ver := func(id string) string {
		b, _ := os.ReadFile(filepath.Join(root, "plugins", id, "plugin.json"))
		return regexp.MustCompile(`"version": "([^"]+)"`).FindStringSubmatch(string(b))[1]
	}
	if ver("alpha") != "1.2.4" || ver("beta") != "1.2.3" || ver("gamma") != "1.3.0" {
		t.Fatalf("alpha %s beta %s gamma %s", ver("alpha"), ver("beta"), ver("gamma"))
	}
	if !strings.Contains(out, "alpha") || strings.Contains(out, "beta") {
		t.Fatalf("%q", out)
	}
	if code, _, _ := do("bump", "--all"); code == 0 {
		t.Fatal("--all without --base accepted")
	}
}

func metaFor(m string) string {
	return `{"origin": "community", "maintainers": [` + m + `], "security_contact": "https://example.com/x"}`
}

const codeownersHead = "* @core\n\n# BEGIN generated from plugins/*/meta.json\n# END generated\n\n/capabilities/ @core\n"

func TestCodeownersBlock(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "zeta", "alpha")
	put(t, root, "plugins/zeta/meta.json", metaFor(`"zed", "@amy"`))
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	put(t, root, "plugins/_template/meta.json", metaFor(`"nobody"`))
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	chdir(t, root)
	if code, _, se := do("codeowners"); code != 0 {
		t.Fatal(se)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS"))
	want := "* @core\n\n# BEGIN generated from plugins/*/meta.json\n/plugins/alpha/ @ann\n/plugins/zeta/ @zed @amy\n# END generated\n\n/capabilities/ @core\n"
	if string(b) != want {
		t.Fatalf("%q", b)
	}
	if code, _, se := do("codeowners", "--check"); code != 0 {
		t.Fatal(se)
	}
}

func TestCodeownersCheckStale(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	chdir(t, root)
	code, _, se := do("codeowners", "--check")
	if code != 1 || !strings.Contains(se, "stale") {
		t.Fatalf("%d %q", code, se)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".github", "CODEOWNERS")); string(b) != codeownersHead {
		t.Fatal("--check wrote the file")
	}
}

func TestCodeownersRefusals(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	chdir(t, root)
	put(t, root, "plugins/alpha/meta.json", metaFor(`"your-github-login"`))
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	if code, _, se := do("codeowners"); code == 0 || !strings.Contains(se, "your-github-login") {
		t.Fatalf("%d %q", code, se)
	}
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	put(t, root, ".github/CODEOWNERS", "* @core\n")
	if code, _, _ := do("codeowners"); code == 0 {
		t.Fatal("missing markers accepted")
	}
}

func TestBuildInfoStartsNoProcess(t *testing.T) {
	oldB, oldG, oldE, oldT := buildTool, goCmd, execTool, tidyCmd
	t.Cleanup(func() { buildTool, goCmd, execTool, tidyCmd = oldB, oldG, oldE, oldT })
	buildTool = func(string, string, []string, io.Writer) error { t.Fatal("build ran"); return nil }
	goCmd = func(string, []string, io.Writer, io.Writer, ...string) error { t.Fatal("go ran"); return nil }
	execTool = func(string, []string, []string) (int, error) { t.Fatal("exec ran"); return 0, nil }
	tidyCmd = func(string, *bytes.Buffer) error { t.Fatal("tidy ran"); return nil }

	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, ".go-version", "1.27.5\n")
	put(t, root, "plugins/alpha/go.mod", "module github.com/InfoDiveLabs/trinetra-plugins/plugins/alpha\n\ngo 1.27.5\n\nrequire "+sdkPath+" v0.1.0\n")
	put(t, root, "plugins/alpha/meta.json", metaJSON)
	chdir(t, root)
	out := filepath.Join(t.TempDir(), "bi")
	sha := strings.Repeat("ab", 20)
	if code, so, se := do("build-info", "--out", out, "--tool-ref", "v0.7.0", "--tool-commit", sha); code != 0 {
		t.Fatalf("%d %s %s", code, so, se)
	}
	dg, err := digestOf(filepath.Join(root, "plugins", "alpha"), "1.27.5")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"go":"go1.27.5","id":"alpha","origin":"first-party","schema":2,"sdk":"v0.1.0","source_sha256":"` + dg + `","trinetra_commit":"` + sha + `","trinetra_ref":"v0.7.0","version":"1.2.3"}` + "\n"
	got, err := os.ReadFile(filepath.Join(out, "alpha.json"))
	if err != nil || string(got) != want {
		t.Fatalf("%v\n%s\nwant\n%s", err, got, want)
	}
	if code, _, _ := do("build-info", "--out", out, "--tool-ref", "v0.7.0", "--tool-commit", "xyz"); code == 0 {
		t.Fatal("bad commit accepted")
	}
}

func TestDigestCommand(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, ".go-version", "1.27.5\n")
	chdir(t, root)
	code, out, se := do("digest", "alpha")
	if code != 0 {
		t.Fatal(se)
	}
	want, _ := digestOf(filepath.Join(root, "plugins", "alpha"), "1.27.5")
	if strings.TrimSpace(out) != want {
		t.Fatalf("%q want %s", out, want)
	}
}

func TestDocsCheck(t *testing.T) {
	dir := t.TempDir()
	var all strings.Builder
	for _, term := range docTerms() {
		all.WriteString(term + "\n")
	}
	for _, f := range docFields {
		all.WriteString("`" + f + "`\n")
	}
	put(t, dir, "sub/a.md", all.String())
	var rows strings.Builder
	for _, p := range manifest.Permissions {
		rows.WriteString("| `" + string(p) + "` | " + manifest.InfoOf(p).Tier.String() + " |\n")
	}
	put(t, dir, "sub/permissions.md", rows.String())
	if code, out, se := do("docs-check", dir); code != 0 {
		t.Fatalf("%d %s %s", code, out, se)
	}
	put(t, dir, "sub/a.md", strings.Replace(all.String(), "dashboard.panel", "", -1))
	code, _, se := do("docs-check", dir)
	if code != 1 || !strings.Contains(se, `"dashboard.panel"`) {
		t.Fatalf("%d %q", code, se)
	}
	put(t, dir, "sub/a.md", strings.Replace(all.String(), "`min_role`", "", -1))
	if code, _, se := do("docs-check", dir); code != 1 || !strings.Contains(se, "`min_role`") {
		t.Fatalf("%d %q", code, se)
	}
	if code, _, _ := do("docs-check", t.TempDir()); code != 1 {
		t.Fatal("empty dir accepted")
	}
}

func TestStrayPluginsEntryRefused(t *testing.T) {
	install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	put(t, root, "plugins/stray.txt", "x")
	gitIn(t, root, "init", "-q", "-b", "main")
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "base")
	chdir(t, root)
	for _, args := range [][]string{{"codeowners"}, {"codeowners", "--check"}, {"bump", "--all", "--base", "main"}} {
		code, _, se := do(args...)
		if code != 1 || !strings.Contains(se, "plugins/stray.txt is not a plain directory") {
			t.Fatalf("%v: %d %q", args, code, se)
		}
	}
	put(t, root, "plugins/stray.txt", "")
	os.Remove(filepath.Join(root, "plugins", "stray.txt"))
	put(t, root, "plugins/.DS_Store", "x")
	if code, _, se := do("codeowners"); code != 0 {
		t.Fatal(se)
	}
}

func TestFmtBumpNewHonourGate(t *testing.T) {
	h := install(t, "v0.9.0")
	root := registryWith(t, "v0.1.0\n", "demo")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	do("fmt")
	do("bump")
	if len(h.execCalls) != 2 || h.execCalls[0][0] != "fmt" || h.execCalls[1][0] != "bump" {
		t.Fatalf("%v", h.execCalls)
	}
	h2 := install(t, "")
	chdir(t, filepath.Join(root, "plugins", "demo"))
	if code, _, _ := do("bump", "--", "."); code != 0 || len(h2.execCalls) != 0 {
		t.Fatalf("%d %v", code, h2.execCalls)
	}
}

func TestUsageListsScaffoldCommands(t *testing.T) {
	_, out, _ := do("help")
	for _, w := range []string{"  new ", "  fmt ", "  bump "} {
		if !strings.Contains(out, w) {
			t.Fatalf("usage lacks %q", w)
		}
	}
	if strings.Contains(out, "codeowners") || strings.Contains(out, "docs-check") {
		t.Fatal("hidden command in usage")
	}
}

func TestNewOutsideRegistryNeedsVersionInDevBuild(t *testing.T) {
	noTidy(t)
	chdir(t, t.TempDir())
	if code, _, _ := do("new", "fresh"); code == 0 {
		t.Fatal("accepted")
	}
}

func TestNewInRegistryPinsToolVersion(t *testing.T) {
	noTidy(t)
	install(t, "")
	root := registryWith(t, "v0.4.7\n")
	chdir(t, root)
	if code, _, se := do("new", "fresh"); code != 0 {
		t.Fatal(se)
	}
	gm, _ := os.ReadFile(filepath.Join(root, "plugins", "fresh", "go.mod"))
	if !strings.Contains(string(gm), sdkPath+" v0.4.7\n") {
		t.Fatalf("%s", gm)
	}
	install(t, "v0.9.9")
	if code, _, se := do("new", "other"); code != 0 {
		t.Fatal(se)
	}
	gm, _ = os.ReadFile(filepath.Join(root, "plugins", "other", "go.mod"))
	if !strings.Contains(string(gm), sdkPath+" v0.4.7\n") {
		t.Fatalf("%s", gm)
	}
}

func TestCodeownersRefusesBadDirNames(t *testing.T) {
	for _, name := range []string{"bad\nname", "star*", "has space", "Upper"} {
		root := registryWith(t, "v0.1.0\n", "alpha")
		put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
		put(t, root, ".github/CODEOWNERS", codeownersHead)
		if err := os.Mkdir(filepath.Join(root, "plugins", name), 0o755); err != nil {
			t.Skip(err)
		}
		chdir(t, root)
		if code, _, se := do("codeowners"); code != 1 || !strings.Contains(se, "plugin id") {
			t.Fatalf("%q: %d %q", name, code, se)
		}
	}
}

func TestCodeownersRefusesSymlinkedMeta(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	outside := filepath.Join(t.TempDir(), "meta.json")
	os.WriteFile(outside, []byte(metaFor(`"ann"`)), 0o644)
	mp := filepath.Join(root, "plugins", "alpha", "meta.json")
	os.Remove(mp)
	if err := os.Symlink(outside, mp); err != nil {
		t.Skip(err)
	}
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	chdir(t, root)
	if code, _, _ := do("codeowners"); code != 1 {
		t.Fatalf("%d", code)
	}
}

func TestCodeownersRefusesDoubleAt(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"@@ann"`))
	put(t, root, ".github/CODEOWNERS", codeownersHead)
	chdir(t, root)
	if code, _, _ := do("codeowners"); code != 1 {
		t.Fatalf("%d", code)
	}
}

func TestCodeownersWriteReplacesSymlink(t *testing.T) {
	root := registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, "plugins/alpha/meta.json", metaFor(`"ann"`))
	outside := filepath.Join(t.TempDir(), "target")
	os.WriteFile(outside, []byte(codeownersHead), 0o644)
	os.MkdirAll(filepath.Join(root, ".github"), 0o755)
	if err := os.Symlink(outside, filepath.Join(root, ".github", "CODEOWNERS")); err != nil {
		t.Skip(err)
	}
	chdir(t, root)
	if code, _, _ := do("codeowners"); code != 1 {
		t.Fatalf("%d", code)
	}
	if b, _ := os.ReadFile(outside); string(b) != codeownersHead {
		t.Fatal("symlink target written")
	}
}

func TestFmtRefusesSymlinkedReadme(t *testing.T) {
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	outside := filepath.Join(t.TempDir(), "victim.md")
	os.WriteFile(outside, []byte("victim\n"), 0o644)
	os.Remove(filepath.Join(dir, "README.md"))
	if err := os.Symlink(outside, filepath.Join(dir, "README.md")); err != nil {
		t.Skip(err)
	}
	if code, _, _ := do("fmt", dir); code != 1 {
		t.Fatalf("%d", code)
	}
	if b, _ := os.ReadFile(outside); string(b) != "victim\n" {
		t.Fatalf("target changed: %q", b)
	}
}

func TestBumpFoldsKeyCase(t *testing.T) {
	install(t, "")
	dir := filepath.Join(t.TempDir(), "demo")
	put(t, dir, "plugin.json", `{"id": "demo", "Version": "1.0.0"}`)
	if code, _, se := do("bump", dir); code != 0 {
		t.Fatal(se)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "plugin.json")); string(b) != `{"id": "demo", "Version": "1.0.1"}` {
		t.Fatalf("%s", b)
	}
	put(t, dir, "plugin.json", `{"version": "1.0.0", "VERSION": "2.0.0"}`)
	if code, _, _ := do("bump", dir); code == 0 {
		t.Fatal("two version keys accepted")
	}
}

func buildInfoRegistry(t *testing.T, gomod, meta string) (root, out string) {
	t.Helper()
	root = registryWith(t, "v0.1.0\n", "alpha")
	put(t, root, ".go-version", "1.27.5\n")
	put(t, root, "plugins/alpha/go.mod", gomod)
	put(t, root, "plugins/alpha/meta.json", meta)
	chdir(t, root)
	return root, filepath.Join(t.TempDir(), "bi")
}

func TestBuildInfoSDKVersionFromRequire(t *testing.T) {
	gm := "module github.com/InfoDiveLabs/trinetra-plugins/plugins/alpha\n\ngo 1.27.5\n\nexclude " + sdkPath + " v9.9.9\n\nrequire (\n\t// " + sdkPath + " v8.8.8\n\t" + sdkPath + " v0.1.0 // pinned\n)\n"
	_, out := buildInfoRegistry(t, gm, metaJSON)
	if code, _, se := do("build-info", "--out", out, "--tool-ref", "v0.7.0", "--tool-commit", strings.Repeat("ab", 20)); code != 0 {
		t.Fatal(se)
	}
	b, _ := os.ReadFile(filepath.Join(out, "alpha.json"))
	if !strings.Contains(string(b), `"sdk":"v0.1.0"`) {
		t.Fatalf("%s", b)
	}
	gm = "module github.com/InfoDiveLabs/trinetra-plugins/plugins/alpha\n\ngo 1.27.5\n\nexclude " + sdkPath + " v9.9.9\n"
	buildInfoRegistry(t, gm, metaJSON)
	if code, _, _ := do("build-info", "--out", out+"2", "--tool-ref", "v0.7.0", "--tool-commit", strings.Repeat("ab", 20)); code == 0 {
		t.Fatal("exclude line taken as the SDK version")
	}
}

func TestBuildInfoRequiresKnownOrigin(t *testing.T) {
	gm := "module github.com/InfoDiveLabs/trinetra-plugins/plugins/alpha\n\ngo 1.27.5\n\nrequire " + sdkPath + " v0.1.0\n"
	_, out := buildInfoRegistry(t, gm, `{"origin": "weird", "maintainers": ["a"], "security_contact": "https://example.com/x"}`)
	if code, _, _ := do("build-info", "--out", out, "--tool-ref", "v0.7.0", "--tool-commit", strings.Repeat("ab", 20)); code == 0 {
		t.Fatal("origin accepted")
	}
}

func TestBuildInfoToolRefAllowlist(t *testing.T) {
	gm := "module github.com/InfoDiveLabs/trinetra-plugins/plugins/alpha\n\ngo 1.27.5\n\nrequire " + sdkPath + " v0.1.0\n"
	_, out := buildInfoRegistry(t, gm, metaJSON)
	for _, ref := range []string{"v0.7.0", "refs/tags/v0.7.0", "feat/x_y-1.2"} {
		if code, _, se := do("build-info", "--out", out, "--tool-ref", ref, "--tool-commit", strings.Repeat("ab", 20)); code != 0 {
			t.Fatalf("%q: %s", ref, se)
		}
	}
	for _, ref := range []string{"a b", "a\u200bb", "a\"b", "é", strings.Repeat("a", 201), "a$b"} {
		if code, _, _ := do("build-info", "--out", out, "--tool-ref", ref, "--tool-commit", strings.Repeat("ab", 20)); code == 0 {
			t.Fatalf("%q accepted", ref)
		}
	}
}

func TestDocsCheckNeedsOnePermissionsDoc(t *testing.T) {
	dir := t.TempDir()
	var all strings.Builder
	for _, term := range docTerms() {
		all.WriteString(term + "\n")
	}
	for _, f := range docFields {
		all.WriteString("`" + f + "`\n")
	}
	put(t, dir, "a.md", all.String())
	if code, _, se := do("docs-check", dir); code != 1 || !strings.Contains(se, "permissions.md") {
		t.Fatalf("%d %q", code, se)
	}
	var rows strings.Builder
	for _, p := range manifest.Permissions {
		rows.WriteString("| `" + string(p) + "` | " + manifest.InfoOf(p).Tier.String() + " |\n")
	}
	put(t, dir, "x/permissions.md", rows.String())
	if code, _, se := do("docs-check", dir); code != 0 {
		t.Fatal(se)
	}
	put(t, dir, "y/permissions.md", rows.String())
	if code, _, se := do("docs-check", dir); code != 1 || !strings.Contains(se, "permissions.md") {
		t.Fatalf("%d %q", code, se)
	}
}

func TestDocsCheckSlotFields(t *testing.T) {
	for _, f := range []string{"order", "section", "icon", "action", "states", "align"} {
		if !slices.Contains(docFields, f) {
			t.Errorf("docFields lacks %q", f)
		}
	}
}
