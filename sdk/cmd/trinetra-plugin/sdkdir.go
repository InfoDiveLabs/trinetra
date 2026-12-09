package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

var sdkModuleRe = regexp.MustCompile(`(?m)^module[ \t]+github\.com/InfoDiveLabs/trinetra/sdk[ \t]*$`)

func sdkNote(sdk string) string {
	return "note: checked against a local SDK at " + sdk + "; this is not what the registry will run"
}

// resolveSDKDir returns the real path of a local SDK checkout.
func resolveSDKDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(abs, "go.mod"))
	if err != nil || !sdkModuleRe.Match(b) {
		return "", fmt.Errorf("--sdk-dir %s is not a checkout of the SDK module", p)
	}
	return abs, nil
}

// workspace writes a go.work for plugin and sdk in a fresh temporary directory.
func workspace(sdk, plugin, goVersion string) (gowork string, cleanup func(), err error) {
	tmp, err := os.MkdirTemp("", "trinetra-plugin-work-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(tmp) }
	if goVersion == "" {
		goVersion = strings.TrimPrefix(runtime.Version(), "go")
	}
	work := "go " + goVersion + "\n\nuse (\n\t" + strconv.Quote(plugin) + "\n\t" + strconv.Quote(sdk) + "\n)\n"
	gowork = filepath.Join(tmp, "go.work")
	if err := os.WriteFile(gowork, []byte(work), 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	return gowork, cleanup, nil
}
