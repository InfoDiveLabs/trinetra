package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

const toolPackage = "github.com/InfoDiveLabs/trinetra/sdk/cmd/trinetra-plugin"

const reexecMarker = "TRINETRA_PLUGIN_REEXEC"

var pinRe = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

var readBuildInfo = debug.ReadBuildInfo

var buildTool = func(out, pkg string, env []string, stderr io.Writer) error {
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = stderr, stderr
	return cmd.Run()
}

var execTool = func(bin string, args, env []string) (int, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if c := ee.ExitCode(); c > 0 {
			return c, nil
		}
		return 1, nil
	}
	return 0, err
}

// selfVersion is the module version this binary was built at; "" or "(devel)" is a development build.
func selfVersion() string {
	bi, ok := readBuildInfo()
	if !ok {
		return ""
	}
	return bi.Main.Version
}

func isRelease(v string) bool { return v != "" && v != "(devel)" }

// readPin reads one pin line from path and checks it against the grammar.
func readPin(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil {
		return "", err
	}
	s, ok := strings.CutSuffix(string(b), "\n")
	if !ok || !pinRe.MatchString(s) {
		return "", fmt.Errorf("%s must hold one line vMAJOR.MINOR.PATCH", path)
	}
	return s, nil
}

// pinned returns the tool version the registry at root pins.
func pinned(root string) (string, error) {
	return readPin(filepath.Join(root, ".sdk-tool-version"))
}

func reexecEnv() []string {
	var env []string
	for _, e := range plugincheck.Env("", "") {
		if strings.HasPrefix(e, "GOFLAGS=") {
			e = "GOFLAGS="
		}
		env = append(env, e)
	}
	return append(env, reexecMarker+"=1")
}

// gate makes a command inside a registry run the registry's pinned tool; done reports that the command is finished with code.
func gate(sub string, args []string, root string, stderr io.Writer) (code int, done bool) {
	if root == "" {
		return 0, false
	}
	pin, err := pinned(root)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin: .sdk-tool-version: %v\n", err)
		return 1, true
	}
	self := selfVersion()
	switch {
	case !isRelease(self):
		fmt.Fprintf(stderr, "note: development build; the registry runs %s\n", pin)
		return 0, false
	case self == pin:
		return 0, false
	case os.Getenv(reexecMarker) == "1":
		fmt.Fprintf(stderr, "cannot run the registry's pinned tool %s: it reports version %s\n", pin, self)
		return 1, true
	}
	refuse := func(err error) (int, bool) {
		fmt.Fprintf(stderr, "cannot run the registry's pinned tool %s\n", pin)
		if err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
		}
		return 2, true
	}
	tmp, err := os.MkdirTemp("", "trinetra-plugin-pin-")
	if err != nil {
		return refuse(err)
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o700); err != nil {
		return refuse(err)
	}
	bin := filepath.Join(tmp, "trinetra-plugin")
	env := reexecEnv()
	var goOut bytes.Buffer
	if err := buildTool(bin, toolPackage+"@"+pin, env, &goOut); err != nil {
		c, d := refuse(nil)
		stderr.Write(goOut.Bytes())
		fmt.Fprintf(stderr, "%v\n", err)
		return c, d
	}
	c, err := execTool(bin, append([]string{sub}, args...), env)
	if err != nil {
		return refuse(err)
	}
	return c, true
}
