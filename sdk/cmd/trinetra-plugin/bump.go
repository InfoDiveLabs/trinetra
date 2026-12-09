package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func cmdFmt(args []string, stdout, stderr io.Writer) int {
	pos, perr := parseFlags(newFlags("fmt"), args)
	if code, done := gate("fmt", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "fmt", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "fmt", err)
	}
	dirs, err := resolveAll([]string{arg})
	if err != nil {
		return usageErr(stderr, "fmt", err)
	}
	readme := filepath.Join(dirs[0], "README.md")
	before, _ := os.ReadFile(readme)
	if err := plugincheck.Fix(dirs[0]); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin fmt: %v\n", err)
		return 1
	}
	if after, _ := os.ReadFile(readme); !bytes.Equal(before, after) {
		fmt.Fprintln(stdout, "README.md: permissions block updated")
	}
	return 0
}

// versionSpan returns the byte range of the string value of the top-level "version" key.
func versionSpan(raw []byte) (start, end int, cur string, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return 0, 0, "", errors.New("plugin.json is not a JSON object")
	}
	found := false
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return 0, 0, "", err
		}
		key, _ := kt.(string)
		isVersion := strings.EqualFold(key, "version")
		from := int(dec.InputOffset())
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return 0, 0, "", err
		}
		if !isVersion {
			continue
		}
		if found {
			return 0, 0, "", errors.New(`plugin.json has two "version" keys`)
		}
		found = true
		to := int(dec.InputOffset())
		if err := json.Unmarshal(v, &cur); err != nil {
			return 0, 0, "", errors.New(`"version" is not a string`)
		}
		end = to
		start = from + strings.IndexByte(string(raw[from:to]), '"')
	}
	if !found {
		return 0, 0, "", errors.New(`plugin.json has no "version"`)
	}
	return start, end, cur, nil
}

func bumpVersion(v, level string) (string, error) {
	p, err := semver.Parse(v)
	if err != nil {
		return "", err
	}
	if p.Pre != "" {
		return "", fmt.Errorf("version %s is a pre-release; edit plugin.json by hand", v)
	}
	switch level {
	case "major":
		p.Major, p.Minor, p.Patch = p.Major+1, 0, 0
	case "minor":
		p.Minor, p.Patch = p.Minor+1, 0
	default:
		p.Patch++
	}
	return p.String(), nil
}

// bumpFile rewrites only the version value in dir/plugin.json.
func bumpFile(dir, level string) (from, to string, err error) {
	path := filepath.Join(dir, "plugin.json")
	st, err := os.Lstat(path)
	if err != nil {
		return "", "", err
	}
	if !st.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a regular file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	s, e, cur, err := versionSpan(raw)
	if err != nil {
		return "", "", err
	}
	next, err := bumpVersion(cur, level)
	if err != nil {
		return "", "", err
	}
	lit, _ := json.Marshal(next)
	out := append(append(append([]byte{}, raw[:s]...), lit...), raw[e:]...)
	return cur, next, plugincheck.WriteFileAtomic(path, out, st.Mode().Perm())
}

func cmdBump(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("bump")
	minor := flags.Bool("minor", false, "")
	major := flags.Bool("major", false, "")
	all := flags.Bool("all", false, "")
	base := flags.String("base", "", "")
	pos, perr := parseFlags(flags, args)
	if code, done := gate("bump", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "bump", perr)
	}
	fail := func(err error) int { return usageErr(stderr, "bump", err) }
	level := "patch"
	switch {
	case *minor && *major:
		return fail(errors.New("--minor and --major exclude each other"))
	case *minor:
		level = "minor"
	case *major:
		level = "major"
	}
	if !*all {
		if *base != "" {
			return fail(errors.New("--base goes with --all"))
		}
		arg, err := oneArg(pos)
		if err != nil {
			return fail(err)
		}
		dirs, err := resolveAll([]string{arg})
		if err != nil {
			return fail(err)
		}
		from, to, err := bumpFile(dirs[0], level)
		if err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin bump: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: %s -> %s\n", safeID(filepath.Base(dirs[0])), from, to)
		return 0
	}
	if *base == "" || len(pos) != 0 {
		return fail(errors.New("--all needs --base REF and takes no plugin arguments"))
	}
	root, err := registryOnly()
	if err != nil {
		return fail(err)
	}
	sha, err := plugincheck.ResolveBase(root, *base)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin bump: %v\n", err)
		return 1
	}
	baseDir, cleanup, err := plugincheck.BaseTree(root, sha)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin bump: %v\n", err)
		return 1
	}
	defer cleanup()
	dirs, err := cleanPlugins(root)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin bump: %v\n", err)
		return 1
	}
	ids := make([]string, len(dirs))
	for i, d := range dirs {
		ids[i] = filepath.Base(d)
	}
	findings, err := plugincheck.BumpCheck(baseDir, root, ids)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin bump: %v\n", err)
		return 1
	}
	failed := false
	for _, f := range findings {
		if f.Reason == "downgrade" {
			fmt.Fprintf(stderr, "trinetra-plugin bump: %s: version went down (%s to %s); fix it by hand\n", safeID(f.ID), f.BaseVersion, f.HeadVersion)
			failed = true
			continue
		}
		from, to, err := bumpFile(filepath.Join(root, "plugins", f.ID), level)
		if err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin bump: %s: %v\n", safeID(f.ID), err)
			failed = true
			continue
		}
		fmt.Fprintf(stdout, "%s: %s -> %s\n", safeID(f.ID), from, to)
	}
	if failed {
		return 1
	}
	return 0
}
