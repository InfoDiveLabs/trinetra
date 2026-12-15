package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

// defaultGo is the Go release a new plugin outside a registry is written for.
const defaultGo = "1.27.5"

//go:embed template/*.tmpl
var templates embed.FS

var templateFuncs = template.FuncMap{"json": func(s string) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}}

var tidyCmd = func(dir string, stderr *bytes.Buffer) error {
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stdout, cmd.Stderr = stderr, stderr
	return cmd.Run()
}

type scaffold struct{ ID, Name, Publisher, Maintainer, SDKVersion, Go string }

func displayName(id string) string {
	parts := strings.Split(id, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func cmdNew(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("new")
	publisher := flags.String("publisher", "Your Name", "")
	maintainer := flags.String("maintainer", placeholder, "")
	sdkVersion := flags.String("sdk-version", "", "")
	pos, perr := parseFlags(flags, args)
	if perr != nil {
		return usageErr(stderr, "new", perr)
	}
	fail := func(err error) int { return usageErr(stderr, "new", err) }
	if len(pos) != 1 {
		return fail(errors.New("new takes one plugin id"))
	}
	id := pos[0]
	if !manifest.IDPattern.MatchString(id) {
		return fail(fmt.Errorf("id %q must match %s", safeID(id), manifest.IDPattern))
	}
	root := cwdRoot()
	ver := *sdkVersion
	switch {
	case ver != "" && !pinRe.MatchString(ver):
		return fail(fmt.Errorf("--sdk-version %q must be vX.Y.Z", safeID(ver)))
	case root != "":
		pin, err := pinned(root)
		if err != nil {
			return fail(fmt.Errorf(".sdk-tool-version: %w", err))
		}
		if ver != "" && ver != pin {
			return fail(fmt.Errorf("--sdk-version %s differs from the registry's .sdk-tool-version %s", ver, pin))
		}
		ver = pin
	case ver == "":
		if ver = selfVersion(); !pinRe.MatchString(ver) {
			return fail(errors.New("this is a development build: pass --sdk-version vX.Y.Z"))
		}
	}
	if !maintainerRe.MatchString(*maintainer) {
		return fail(fmt.Errorf("--maintainer %q must be a GitHub handle", safeID(*maintainer)))
	}
	if strings.TrimSpace(*publisher) == "" {
		return fail(errors.New("--publisher is empty"))
	}

	goVer := defaultGo
	dst := id
	if root != "" {
		v, err := readGoVersion(root)
		if err != nil {
			return fail(err)
		}
		goVer, dst = v, filepath.Join(root, "plugins", id)
	}
	if _, err := os.Lstat(dst); err == nil {
		return fail(fmt.Errorf("%s already exists", dst))
	}
	data := scaffold{ID: id, Name: displayName(id), Publisher: *publisher, Maintainer: strings.TrimPrefix(*maintainer, "@"), SDKVersion: ver, Go: goVer}
	files, err := render(data)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin new: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin new: %v\n", err)
		return 1
	}
	if err := os.Mkdir(dst, 0o755); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin new: %v\n", err)
		return 1
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dst, name), b, 0o644); err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin new: %v\n", err)
			return 1
		}
	}
	if err := plugincheck.Fix(dst); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin new: %v\n", err)
		return 1
	}
	isPlaceholder := strings.EqualFold(data.Maintainer, placeholder)
	ownersFailed := false
	if root != "" && !isPlaceholder {
		if _, err := syncOwners(root, false); err != nil {
			fmt.Fprintf(stderr, ".github/CODEOWNERS was not regenerated: %v; the files are kept; run trinetra-plugin codeowners\n", err)
			ownersFailed = true
		}
	}
	fmt.Fprintf(stdout, "created %s\n", dst)
	var tidyOut bytes.Buffer
	if err := tidyCmd(dst, &tidyOut); err != nil {
		fmt.Fprintf(stderr, "go mod tidy failed: %v\n%s\nthe files are kept; run `go mod tidy` in %s once the SDK %s is reachable\n", err, strings.TrimSpace(tidyOut.String()), dst, ver)
		return 1
	}
	if ownersFailed {
		return 1
	}
	switch {
	case isPlaceholder && root != "":
		fmt.Fprintln(stderr, "note: set a real maintainer in meta.json, then run trinetra-plugin codeowners, before opening a pull request")
	case isPlaceholder:
		fmt.Fprintln(stderr, "note: set a real maintainer in meta.json before opening a pull request")
	}
	return 0
}

func render(data scaffold) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, name := range []string{"go.mod", "plugin.json", "main.go", "main_test.go", "README.md", "meta.json"} {
		src, err := templates.ReadFile("template/" + name + ".tmpl")
		if err != nil {
			return nil, err
		}
		t, err := template.New(name).Funcs(templateFuncs).Parse(string(src))
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		if err := t.Execute(&b, data); err != nil {
			return nil, err
		}
		out[name] = b.Bytes()
	}
	return out, nil
}
