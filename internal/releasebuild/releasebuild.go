// Package releasebuild is the single definition of how the linux release
// binaries are built, shared by the Makefile, the release workflow and
// `trinetra-release cosign --rebuild`.
package releasebuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const versionPkg = "github.com/InfoDiveLabs/trinetra/internal/version.Version"

// Target is one release artifact.
type Target struct {
	Cmd  string
	Arch string
}

// Name is the release asset file name.
func (t Target) Name() string { return t.Cmd + "-linux-" + t.Arch }

// Targets lists the nine linux release artifacts in build order.
func Targets() []Target {
	var out []Target
	for _, arch := range []string{"amd64", "arm64", "arm"} {
		for _, c := range []string{"trinetra", "trinetra-ctl", "trinetra-web"} {
			out = append(out, Target{Cmd: c, Arch: arch})
		}
	}
	return out
}

// Args returns the go command line for one target. prod strips symbols and
// trims paths; both modes disable VCS stamping so the output depends only on
// the source tree and version.
func Args(t Target, version string, prod bool, out string) []string {
	a := []string{"build"}
	ldflags := "-X " + versionPkg + "=" + version
	if prod {
		a = append(a, "-trimpath")
		ldflags = "-s -w " + ldflags
	}
	return append(a, "-buildvcs=false", "-mod=readonly", "-ldflags", ldflags, "-o", out, "./cmd/"+t.Cmd)
}

var pinned = map[string]bool{
	"GOOS": true, "GOARCH": true, "GOARM": true, "GOAMD64": true, "GOARM64": true,
	"CGO_ENABLED": true, "GOFLAGS": true, "GOEXPERIMENT": true, "GOWORK": true,
}

// Env returns the build environment: the ambient one with every variable that
// can change the output overridden. A non-empty toolchain pins GOTOOLCHAIN.
func Env(t Target, toolchain string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if pinned[k] || strings.HasPrefix(k, "CGO_") || (toolchain != "" && k == "GOTOOLCHAIN") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GOOS=linux", "GOARCH="+t.Arch, "CGO_ENABLED=0",
		"GOAMD64=v1", "GOARM64=v8.0", "GOFLAGS=", "GOEXPERIMENT=", "GOWORK=off",
	)
	if t.Arch == "arm" {
		env = append(env, "GOARM=7")
	}
	if toolchain != "" {
		env = append(env, "GOTOOLCHAIN="+toolchain)
	}
	return env
}

var (
	goLine        = regexp.MustCompile(`(?m)^go\s+(\d+\.\d+\.\d+)\s*$`)
	toolchainLine = regexp.MustCompile(`(?m)^toolchain\s+(go\d+\.\d+\.\d+)\s*$`)
)

// Toolchain returns the exact Go toolchain go.mod selects: its toolchain line,
// else its go line (which must be a full x.y.z version).
func Toolchain(goMod []byte) (string, error) {
	if m := toolchainLine.FindSubmatch(goMod); m != nil {
		return string(m[1]), nil
	}
	if m := goLine.FindSubmatch(goMod); m != nil {
		return "go" + string(m[1]), nil
	}
	return "", fmt.Errorf("go.mod has no exact go x.y.z or toolchain line")
}

// Build compiles every target from src into outDir.
func Build(src, outDir, version string, prod bool, toolchain string) error {
	outDir, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, t := range Targets() {
		cmd := exec.Command("go", Args(t, version, prod, filepath.Join(outDir, t.Name()))...)
		cmd.Dir = src
		cmd.Env = Env(t, toolchain)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build %s: %w", t.Name(), err)
		}
	}
	return nil
}
