package releasebuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTargetsAreTheNineLinuxArtifacts(t *testing.T) {
	want := []string{
		"trinetra-linux-amd64", "trinetra-ctl-linux-amd64", "trinetra-web-linux-amd64",
		"trinetra-linux-arm64", "trinetra-ctl-linux-arm64", "trinetra-web-linux-arm64",
		"trinetra-linux-arm", "trinetra-ctl-linux-arm", "trinetra-web-linux-arm",
	}
	var got []string
	for _, tg := range Targets() {
		got = append(got, tg.Name())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
}

func TestArgsProd(t *testing.T) {
	tg := Target{Cmd: "trinetra-ctl", Arch: "arm64"}
	got := Args(tg, "v1.2.3", true, "/out/x")
	want := []string{
		"build", "-trimpath", "-buildvcs=false", "-mod=readonly",
		"-ldflags", "-s -w -X github.com/InfoDiveLabs/trinetra/internal/version.Version=v1.2.3",
		"-o", "/out/x", "./cmd/trinetra-ctl",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func TestArgsDevKeepsSymbols(t *testing.T) {
	got := strings.Join(Args(Target{Cmd: "trinetra", Arch: "amd64"}, "v1", false, "o"), " ")
	if strings.Contains(got, "-s -w") || strings.Contains(got, "-trimpath") {
		t.Fatalf("dev args must not strip or trim: %s", got)
	}
	if !strings.Contains(got, "-buildvcs=false") {
		t.Fatalf("dev args must still disable vcs stamping: %s", got)
	}
}

func TestEnvPinsEverythingThatChangesOutput(t *testing.T) {
	t.Setenv("GOFLAGS", "-tags=evil")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOAMD64", "v3")
	t.Setenv("GOEXPERIMENT", "boringcrypto")
	t.Setenv("CGO_CFLAGS", "-O3")
	env := Env(Target{Cmd: "trinetra", Arch: "arm"}, "go1.24.2")
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := m[k]; dup {
			t.Fatalf("duplicate %s in env", k)
		}
		m[k] = v
	}
	want := map[string]string{
		"GOOS": "linux", "GOARCH": "arm", "GOARM": "7", "CGO_ENABLED": "0",
		"GOAMD64": "v1", "GOARM64": "v8.0", "GOFLAGS": "", "GOEXPERIMENT": "",
		"GOWORK": "off", "GOTOOLCHAIN": "go1.24.2",
	}
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			t.Errorf("%s = %q (present=%v), want %q", k, got, ok, v)
		}
	}
	if _, ok := m["CGO_CFLAGS"]; ok {
		t.Error("CGO_CFLAGS leaked into the build env")
	}
}

func TestEnvNoToolchainLeavesAmbient(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "local")
	for _, kv := range Env(Target{Cmd: "trinetra", Arch: "amd64"}, "") {
		if strings.HasPrefix(kv, "GOTOOLCHAIN=") && kv != "GOTOOLCHAIN=local" {
			t.Fatalf("unexpected %s", kv)
		}
	}
}

func TestToolchain(t *testing.T) {
	cases := []struct {
		mod, want string
		err       bool
	}{
		{"module x\n\ngo 1.24.2\n", "go1.24.2", false},
		{"module x\n\ngo 1.24.2\n\ntoolchain go1.24.5\n", "go1.24.5", false},
		{"module x\n\ngo 1.24\n", "", true},
		{"module x\n", "", true},
		{"module x\ngo 1.24.2\ntoolchain default\n", "go1.24.2", false},
	}
	for _, c := range cases {
		got, err := Toolchain([]byte(c.mod))
		if (err != nil) != c.err || got != c.want {
			t.Errorf("Toolchain(%q) = %q, %v; want %q err=%v", c.mod, got, err, c.want, c.err)
		}
	}
}

func TestBuildIsDeterministicAcrossTargets(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles real binaries")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool")
	}
	src := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module github.com/InfoDiveLabs/trinetra\n\ngo 1.24.2\n")
	write("internal/version/version.go", "package version\n\nvar Version string\n")
	for _, c := range []string{"trinetra", "trinetra-ctl", "trinetra-web"} {
		write("cmd/"+c+"/main.go", "package main\n\nimport \"github.com/InfoDiveLabs/trinetra/internal/version\"\n\nfunc main() { println(version.Version) }\n")
	}
	out1, out2 := t.TempDir(), t.TempDir()
	if err := Build(src, out1, "v9.9.9", true, ""); err != nil {
		t.Fatal(err)
	}
	if err := Build(src, out2, "v9.9.9", true, ""); err != nil {
		t.Fatal(err)
	}
	for _, tg := range Targets() {
		a, err := os.ReadFile(filepath.Join(out1, tg.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(out2, tg.Name()))
		if len(a) == 0 || string(a) != string(b) {
			t.Fatalf("%s not deterministic", tg.Name())
		}
	}
}
