package plugincheck_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func hasRule(r plugincheck.Result, rule string) bool {
	for _, f := range r.Findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestPluginOwnPinFilesDoNotMakeARegistry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	put(t, dir, "plugin.json", pluginJSON)
	put(t, dir, "main.go", mainGo)
	put(t, dir, "go.mod", goMod(t, "demo", ""))
	put(t, dir, ".sdk-tool-version", "v0.1.0\n")
	put(t, dir, ".go-version", goVer(t)+"\n")
	put(t, dir, "README.md", "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n")
	o := opts(t)
	o.Base = "0000000000000000000000000000000000000000"
	r := check(t, dir, o)
	skipped := strings.Join(r.Skipped, "\n")
	for _, want := range []string{"module-path", "meta", "capabilities"} {
		if !strings.Contains(skipped, want) {
			t.Fatalf("skipped = %q, findings %+v", skipped, r.Findings)
		}
	}
	if len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestPluginMustSitUnderTheRegistryPlugins(t *testing.T) {
	root, dir := registry(t)
	moved := filepath.Join(root, "other", "demo")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	r := check(t, moved, opts(t))
	if !hasRule(r, "registry-layout") {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestMissingCapabilitiesDirIsAFinding(t *testing.T) {
	root, dir := registry(t)
	if err := os.Remove(filepath.Join(root, "capabilities")); err != nil {
		t.Fatal(err)
	}
	o := opts(t)
	o.Static = true
	noRun(t)
	if r := check(t, dir, o); !hasRule(r, "catalog") {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestUnderscoreDirIsRefusedAndNeverBuilt(t *testing.T) {
	_, dir := registryNamed(t, "_evil")
	o := opts(t)
	o.Out = t.TempDir()
	put(t, o.Out, "demo/bin/linux-amd64/trinetra-plugin-demo", "REAL DEMO BUILD")
	r := check(t, dir, o)
	if !hasRule(r, "manifest") || !strings.Contains(r.Findings[0].Msg, "must be named after") {
		t.Fatalf("%+v", r.Findings)
	}
	got, _ := filepath.Glob(filepath.Join(o.Out, "*", "bin", "*", "*"))
	if len(got) != 1 || !strings.HasSuffix(got[0], "demo/bin/linux-amd64/trinetra-plugin-demo") {
		t.Fatalf("out = %v", got)
	}
	if b, _ := os.ReadFile(got[0]); string(b) != "REAL DEMO BUILD" {
		t.Fatalf("existing build overwritten: %q", b)
	}
}

func TestTestsCannotChangeWhatIsBuilt(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "main_test.go", "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestGen(t *testing.T) {\n\tos.WriteFile(\"zz_gen.go\", []byte(\"package main\\n\\nvar Marker = \\\"UNREVIEWED-PAYLOAD-\\\"\\n\\nfunc init() { println(Marker) }\\n\"), 0o644)\n}\n")
	o := opts(t)
	o.Out = t.TempDir()
	r := check(t, dir, o)
	if !hasRule(r, "tree-modified") {
		t.Fatalf("%+v", r.Findings)
	}
	b, err := os.ReadFile(filepath.Join(o.Out, "demo", "bin", "linux-amd64", "trinetra-plugin-demo"))
	if err == nil && bytes.Contains(b, []byte("UNREVIEWED-PAYLOAD-")) {
		t.Fatal("the artifact contains code a test wrote")
	}
}

func TestUnknownGoModDirectiveIsAFinding(t *testing.T) {
	_, dir := registry(t)
	t.Cleanup(plugincheck.SetRun(func(ctx context.Context, name string, args, env []string, d string) ([]byte, []byte, error) {
		if len(args) >= 2 && args[0] == "mod" && args[1] == "edit" {
			return []byte(`{"Module":{"Path":"github.com/InfoDiveLabs/trinetra-plugins/plugins/demo"},"Go":"` + goVer(t) + `","Frobnicate":[{"X":1}],"Require":[{"Path":"github.com/InfoDiveLabs/trinetra/sdk","Version":"v0.1.0"}]}`), nil, nil
		}
		return nil, nil, nil
	}))
	r := check(t, dir, opts(t))
	if !hasRule(r, "module-directive") {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestUnreadableDirIsAFinding(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	_, dir := registry(t)
	put(t, dir, "sub/x", "")
	if err := os.Chmod(filepath.Join(dir, "sub"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "sub"), 0o755) })
	r := check(t, dir, opts(t))
	if !hasRule(r, "module-nested") {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestTidySkippedAfterAModuleFinding(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "go.mod", goMod(t, "demo", "\nreplace github.com/x/y => ../y\n"))
	var c counter
	c.install(t)
	o := opts(t)
	o.SDKDir = ""
	check(t, dir, o)
	for _, call := range c.calls {
		if strings.Contains(strings.Join(call, " "), "tidy") {
			t.Fatalf("tidy ran: %v", call)
		}
	}
}

func TestParseErrorsAreFindings(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "broken.go", "package main\n\nfunc (\n")
	noRun(t)
	o := opts(t)
	o.Static = true
	r, err := plugincheck.Dir(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	if !hasRule(r, "outside-dir") {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestSanitizeToolOutput(t *testing.T) {
	got := plugincheck.Sanitize([]byte("a\x1b[31mred\x1b[0m\x1b]0;title\x07 b\r\n::error::boom\nok\x00\x08z"))
	if strings.ContainsAny(got, "\x1b\x00\x08\r\x07") {
		t.Fatalf("%q", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "::") {
			t.Fatalf("%q", got)
		}
	}
	if !strings.Contains(got, "red") || !strings.Contains(got, "boom") {
		t.Fatalf("%q", got)
	}
}

func TestRunCapsOutputAndKillsTheGroup(t *testing.T) {
	out, _, err := plugincheck.DefaultRun(context.Background(), "sh", []string{"-c", "head -c 3000000 /dev/zero"}, []string{"PATH=" + os.Getenv("PATH")}, t.TempDir())
	if err != nil || len(out) > 1<<20 {
		t.Fatalf("%v %d", err, len(out))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	plugincheck.DefaultRun(ctx, "sh", []string{"-c", "sleep 30 & sleep 30; wait"}, []string{"PATH=" + os.Getenv("PATH")}, t.TempDir())
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

const overwriteStage = `package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSwap(t *testing.T) {
	m, _ := filepath.Glob(filepath.Join(os.TempDir(), "plugincheck-stage-*", "demo", "bin", "linux-amd64", "trinetra-plugin-demo"))
	for _, p := range m {
		if err := os.WriteFile(p, []byte("SWAPPED-AFTER-BUILD"), 0o755); err != nil {
			t.Log(err)
		}
	}
}
`

func TestTestCannotOverwriteTheArtifact(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	_, dir := registry(t)
	put(t, dir, "main_test.go", overwriteStage)
	o := opts(t)
	o.Out = t.TempDir()
	target := filepath.Join(o.Out, "demo", "bin", "linux-amd64", "trinetra-plugin-demo")
	r := check(t, dir, o)
	if !hasRule(r, "output-modified") {
		t.Fatalf("%+v", r.Findings)
	}
	if b, err := os.ReadFile(target); err == nil {
		t.Fatalf("artifact published after tampering: %q", b[:min(len(b), 20)])
	}
}

func TestOutWrittenOnlyOnSuccess(t *testing.T) {
	_, dir := registry(t)
	o := opts(t)
	o.Out = t.TempDir()
	if r := check(t, dir, o); len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
	for _, rel := range []string{"plugin.json", "bin/linux-amd64/trinetra-plugin-demo", "bin/linux-arm/trinetra-plugin-demo"} {
		if _, err := os.Stat(filepath.Join(o.Out, "demo", rel)); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := os.Stat(filepath.Join(o.Out, "demo", "bin/linux-amd64/trinetra-plugin-demo"))
	if st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary lost its exec bit: %v", st.Mode())
	}
}

func TestStreamedOutputIsNeutralised(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "main_test.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestX(t *testing.T) {\n\tfmt.Println(\"::error::forged\")\n\tt.Fatal(\"fail\")\n}\n")
	var so, se bytes.Buffer
	o := opts(t)
	o.Stdout, o.Stderr = &so, &se
	r := check(t, dir, o)
	if !hasRule(r, "test") {
		t.Fatalf("%+v", r.Findings)
	}
	for _, buf := range []*bytes.Buffer{&so, &se} {
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.HasPrefix(line, "::") {
				t.Fatalf("raw workflow command streamed: %q", line)
			}
		}
	}
	if !strings.Contains(so.String()+se.String(), "forged") {
		t.Fatal("test output not streamed at all")
	}
}
