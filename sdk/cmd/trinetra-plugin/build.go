package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

var goCmd = func(dir string, env []string, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

var goVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

type workdir struct {
	dir, root string
	env       []string
	cleanup   func()
}

// prepare resolves the plugin directory and the closed environment for go commands in it.
func prepare(arg, sdk string, stderr io.Writer) (*workdir, error) {
	dirs, err := resolveAll([]string{arg})
	if err != nil {
		return nil, err
	}
	w := &workdir{dir: dirs[0], root: rootOfDir(dirs[0]), cleanup: func() {}}
	goVersion := ""
	if w.root != "" {
		b, err := os.ReadFile(filepath.Join(w.root, ".go-version"))
		if err != nil {
			return nil, err
		}
		if goVersion = strings.TrimSpace(string(b)); !goVersionRe.MatchString(goVersion) {
			return nil, fmt.Errorf(".go-version: %q is not X.Y.Z", goVersion)
		}
	}
	gowork := ""
	if sdk != "" {
		abs, err := resolveSDKDir(sdk)
		if err != nil {
			return nil, err
		}
		if gowork, w.cleanup, err = workspace(abs, w.dir, goVersion); err != nil {
			return nil, err
		}
		fmt.Fprintln(stderr, sdkNote(abs))
	}
	w.env = plugincheck.Env(goVersion, gowork)
	return w, nil
}

func oneArg(pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return ".", nil
	case 1:
		return pos[0], nil
	}
	return "", errors.New("one plugin directory at most")
}

func cmdTest(args []string, stdout, stderr io.Writer) int {
	var extra []string
	for i, a := range args {
		if a == "--" {
			args, extra = args[:i], args[i+1:]
			break
		}
	}
	flags := newFlags("test")
	sdk := flags.String("sdk-dir", "", "")
	pos, perr := parseFlags(flags, args)
	if code, done := gate("test", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "test", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "test", err)
	}
	w, err := prepare(arg, *sdk, stderr)
	if err != nil {
		return usageErr(stderr, "test", err)
	}
	defer w.cleanup()
	for _, step := range [][]string{{"vet", "./..."}, append([]string{"test", "-count=1", "./..."}, extra...)} {
		if err := goCmd(w.dir, w.env, stdout, stderr, step...); err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin test: go %s: %v\n", step[0], err)
			return 1
		}
	}
	return 0
}

type target struct{ goos, goarch string }

func cmdBuild(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("build")
	matrix := flags.Bool("matrix", false, "")
	out := flags.String("out", "", "")
	sdk := flags.String("sdk-dir", "", "")
	pos, perr := parseFlags(flags, args)
	if code, done := gate("build", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "build", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "build", err)
	}
	w, err := prepare(arg, *sdk, stderr)
	if err != nil {
		return usageErr(stderr, "build", err)
	}
	defer w.cleanup()
	dst, err := buildPlugin(w, *out, *matrix, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin build: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, dst)
	return 0
}

func buildPlugin(w *workdir, out string, matrix bool, stdout, stderr io.Writer) (string, error) {
	raw, err := os.ReadFile(filepath.Join(w.dir, "plugin.json"))
	if err != nil {
		return "", err
	}
	m, err := manifest.DecodeSource(raw)
	if err != nil {
		return "", err
	}
	if !manifest.IDPattern.MatchString(m.ID) {
		return "", fmt.Errorf("id %q is not valid", m.ID)
	}
	if out == "" {
		out = filepath.Join(w.dir, "dist")
	} else if out, err = filepath.Abs(out); err != nil {
		return "", err
	}
	dst := filepath.Join(out, m.ID)
	if err := os.RemoveAll(dst); err != nil {
		return "", err
	}
	targets := []target{{runtime.GOOS, runtime.GOARCH}}
	if matrix {
		targets = []target{{"linux", "amd64"}, {"linux", "arm64"}, {"linux", "arm"}}
	}
	for _, t := range targets {
		bin := filepath.Join(dst, "bin", t.goos+"-"+t.goarch, manifest.BinaryName(m.ID))
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			return "", err
		}
		env := append(append([]string{}, w.env...), "GOOS="+t.goos, "GOARCH="+t.goarch, "GOARM=7")
		if err := goCmd(w.dir, env, stdout, stderr, "build", "-trimpath", "-buildvcs=false", "-o", bin, "."); err != nil {
			return "", fmt.Errorf("%s/%s: %w", t.goos, t.goarch, err)
		}
	}
	if err := copyFile(filepath.Join(w.dir, "plugin.json"), filepath.Join(dst, "plugin.json")); err != nil {
		return "", err
	}
	for _, sub := range []string{"files", "contracts"} {
		if err := copyTree(filepath.Join(w.dir, sub), filepath.Join(dst, sub)); err != nil {
			return "", err
		}
	}
	if _, err := pack.FillHashes(dst, "plugin.json"); err != nil {
		return "", err
	}
	return dst, nil
}

var platformRe = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

func cmdPackage(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("package")
	goos := flags.String("os", runtime.GOOS, "")
	goarch := flags.String("arch", runtime.GOARCH, "")
	out := flags.String("out", "", "")
	pos, perr := parseFlags(flags, args)
	if code, done := gate("package", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "package", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "package", err)
	}
	if !platformRe.MatchString(*goos) || !platformRe.MatchString(*goarch) {
		return usageErr(stderr, "package", errors.New("--os and --arch must be plain names"))
	}
	dirs, err := resolveAll([]string{arg})
	if err != nil {
		return usageErr(stderr, "package", err)
	}
	dir := dirs[0]
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v\n", err)
		return 1
	}
	src, err := manifest.DecodeSource(raw)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v\n", err)
		return 1
	}
	build := filepath.Join(dir, "dist", src.ID)
	braw, err := os.ReadFile(filepath.Join(build, "plugin.json"))
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v (run build first)\n", err)
		return 1
	}
	m, err := manifest.Decode(braw)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v\n", err)
		return 1
	}
	if *out == "" {
		*out = filepath.Join(dir, "dist")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v\n", err)
		return 1
	}
	name := fmt.Sprintf("%s-%s-%s-%s.tgz", m.ID, m.Version, *goos, *goarch)
	path := filepath.Join(*out, name)
	sum, size, err := pack.Write(build, *goos, *goarch, path, nil)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin package: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\nsha256 %s\nsize %d\n", path, sum, size)
	return 0
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	if _, err := os.Lstat(src); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		switch {
		case d.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case d.Type().IsRegular():
			return copyFile(p, filepath.Join(dst, rel))
		}
		return fmt.Errorf("%s: only regular files are allowed", p)
	})
}
