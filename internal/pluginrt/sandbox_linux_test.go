//go:build linux

package pluginrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	rlimitChildEnv  = "TRINETRA_RLIMIT_CHILD"
	rlimitHelperEnv = "TRINETRA_RLIMIT_HELPER"
)

const rlimitHelperSrc = `package main

import "fmt"

func main() {
	b := make([]byte, 64<<20)
	for i := range b {
		b[i] = byte(i)
	}
	fmt.Println("ok", len(b))
}
`

// The helper is built without the test's flags: a -race test binary reserves far more
// memory than any plugin and cannot be the program measured against the plugin limits.
func buildRlimitHelper(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(rlimitHelperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module rlimithelper\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "helper")
	cmd := exec.Command(gobin, "build", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, b)
	}
	return out
}

func TestRlimitsLetAGoProgramStart(t *testing.T) {
	if os.Getenv(rlimitChildEnv) == "apply" {
		rl, err := Rlimits(DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rl {
			if r.Resource == rlimitNproc {
				continue
			}
			if err := syscall.Setrlimit(r.Resource, &syscall.Rlimit{Cur: r.Cur, Max: r.Max}); err != nil {
				t.Fatal(err)
			}
		}
		helper := os.Getenv(rlimitHelperEnv)
		if err := syscall.Exec(helper, []string{helper}, os.Environ()); err != nil {
			t.Fatal(err)
		}
		return
	}
	helper := buildRlimitHelper(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRlimitsLetAGoProgramStart$")
	cmd.Env = append(os.Environ(), rlimitChildEnv+"=apply", rlimitHelperEnv+"="+helper)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("a Go program could not start under the plugin rlimits: %v\n%s", err, out)
	}
	if want := "ok 67108864"; !strings.Contains(string(out), want) {
		t.Fatalf("helper output %q, want %q", out, want)
	}
}
