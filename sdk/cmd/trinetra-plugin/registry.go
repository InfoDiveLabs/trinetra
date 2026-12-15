package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

var maintainerRe = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

var toolRefRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

const (
	ownersBegin = "# BEGIN generated from plugins/*/meta.json"
	ownersEnd   = "# END generated"
	placeholder = "your-github-login"
)

func readGoVersion(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, ".go-version"))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !goVersionRe.MatchString(v) {
		return "", fmt.Errorf(".go-version: %q is not X.Y.Z", v)
	}
	return v, nil
}

func digestOf(dir, goVersion string) (string, error) { return plugincheck.SourceDigest(dir, goVersion) }

func registryOnly() (string, error) {
	root := cwdRoot()
	if root == "" {
		return "", errors.New("needs a registry checkout (no .sdk-tool-version above the working directory)")
	}
	return root, nil
}

// cleanPlugins lists the plugin directories and fails when plugins/ holds anything else.
func cleanPlugins(root string) ([]string, error) {
	dirs, bad, err := registryPlugins(root)
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, errors.New(strings.Join(bad, "; "))
	}
	for _, d := range dirs {
		if id := filepath.Base(d); !manifest.IDPattern.MatchString(id) {
			return nil, fmt.Errorf("plugin id %q under plugins/ must match %s", safeID(id), manifest.IDPattern)
		}
	}
	return dirs, nil
}

func ownersLines(root string) (string, error) {
	dirs, err := cleanPlugins(root)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, d := range dirs {
		id := filepath.Base(d)
		m, err := plugincheck.ReadMeta(d)
		if err != nil {
			return "", fmt.Errorf("%s: %w", safeID(id), err)
		}
		if len(m.Maintainers) == 0 {
			return "", fmt.Errorf("%s: meta.json has no maintainers", safeID(id))
		}
		fmt.Fprintf(&b, "/plugins/%s/", id)
		for _, mt := range m.Maintainers {
			if !maintainerRe.MatchString(mt) {
				return "", fmt.Errorf("%s: maintainer %q is not a GitHub handle", safeID(id), safeID(mt))
			}
			h := strings.TrimPrefix(mt, "@")
			if strings.EqualFold(h, placeholder) {
				return "", fmt.Errorf("%s: maintainer is still the placeholder %s", safeID(id), placeholder)
			}
			b.WriteString(" @" + h)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func syncOwners(root string, check bool) (stale bool, err error) {
	lines, err := ownersLines(root)
	if err != nil {
		return false, err
	}
	dir := filepath.Join(root, ".github")
	path := filepath.Join(dir, "CODEOWNERS")
	st, err := os.Lstat(dir)
	if err == nil && !st.IsDir() {
		err = fmt.Errorf("%s is not a plain directory", dir)
	}
	if err == nil {
		st, err = os.Lstat(path)
	}
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	var cur []byte
	if err == nil {
		cur, err = os.ReadFile(path)
	}
	if err != nil {
		return false, err
	}
	text := string(cur)
	s, e, err := ownersBlock(text)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	next := text[:s] + lines + text[e:]
	if next == text {
		return false, nil
	}
	if check {
		return true, nil
	}
	return false, plugincheck.WriteFileAtomic(path, []byte(next), 0o644)
}

func ownersBlock(text string) (start, end int, err error) {
	for _, m := range []string{ownersBegin, ownersEnd} {
		if strings.Count(text, m) != 1 {
			return 0, 0, fmt.Errorf("%q must appear exactly once", m)
		}
	}
	start, end = -1, -1
	heads := 0
	off := 0
	for _, ln := range strings.SplitAfter(text, "\n") {
		body := strings.TrimSuffix(ln, "\n")
		switch {
		case body == ownersBegin:
			start = off + len(ln)
		case body == ownersEnd:
			if start < 0 {
				return 0, 0, fmt.Errorf("%q must come before %q", ownersBegin, ownersEnd)
			}
			end = off
		case strings.Contains(body, ownersBegin) || strings.Contains(body, ownersEnd):
			return 0, 0, fmt.Errorf("%q and %q must each be a whole line", ownersBegin, ownersEnd)
		case start < 0 && strings.TrimSpace(body) != "" && !strings.HasPrefix(strings.TrimSpace(body), "#"):
			if f := strings.Fields(body); heads > 0 || f[0] != "*" {
				return 0, 0, fmt.Errorf("only one \"*\" rule may come before the generated block")
			}
			heads++
		}
		off += len(ln)
	}
	if start < 0 || end < 0 {
		return 0, 0, fmt.Errorf("%q and %q must each be a whole line", ownersBegin, ownersEnd)
	}
	return start, end, nil
}

func cmdCodeowners(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("codeowners")
	check := flags.Bool("check", false, "")
	pos, perr := parseFlags(flags, args)
	if perr != nil {
		return usageErr(stderr, "codeowners", perr)
	}
	if len(pos) != 0 {
		return usageErr(stderr, "codeowners", errors.New("takes no arguments"))
	}
	root, err := registryOnly()
	if err != nil {
		return usageErr(stderr, "codeowners", err)
	}
	stale, err := syncOwners(root, *check)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin codeowners: %v\n", err)
		return 1
	}
	if stale {
		fmt.Fprintln(stderr, "trinetra-plugin codeowners: .github/CODEOWNERS is stale; run `trinetra-plugin codeowners`")
		return 1
	}
	return 0
}

func cmdDigest(args []string, stdout, stderr io.Writer) int {
	pos, perr := parseFlags(newFlags("digest"), args)
	if perr != nil {
		return usageErr(stderr, "digest", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "digest", err)
	}
	dirs, err := resolveAll([]string{arg})
	if err != nil {
		return usageErr(stderr, "digest", err)
	}
	root := rootOfDir(dirs[0])
	if root == "" {
		return usageErr(stderr, "digest", errors.New("the plugin is not inside a registry checkout"))
	}
	gv, err := readGoVersion(root)
	if err != nil {
		return usageErr(stderr, "digest", err)
	}
	dg, err := digestOf(dirs[0], gv)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin digest: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, dg)
	return 0
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func cmdBuildInfo(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("build-info")
	out := flags.String("out", "", "")
	ref := flags.String("tool-ref", "", "")
	commit := flags.String("tool-commit", "", "")
	pos, perr := parseFlags(flags, args)
	if perr != nil {
		return usageErr(stderr, "build-info", perr)
	}
	fail := func(err error) int { return usageErr(stderr, "build-info", err) }
	switch {
	case len(pos) != 0:
		return fail(errors.New("takes no arguments"))
	case *out == "" || *ref == "":
		return fail(errors.New("--out and --tool-ref are required"))
	case !commitRe.MatchString(*commit):
		return fail(errors.New("--tool-commit must be a full lowercase hex commit id"))
	case !toolRefRe.MatchString(*ref):
		return fail(errors.New("--tool-ref must match " + toolRefRe.String()))
	}
	root, err := registryOnly()
	if err != nil {
		return fail(err)
	}
	gv, err := readGoVersion(root)
	if err != nil {
		return fail(err)
	}
	dirs, err := cleanPlugins(root)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin build-info: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin build-info: %v\n", err)
		return 1
	}
	for _, d := range dirs {
		doc, id, err := buildInfo(d, gv, *ref, *commit)
		if err == nil {
			err = os.WriteFile(filepath.Join(*out, id+".json"), doc, 0o644)
		}
		if err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin build-info: %s: %v\n", safeID(filepath.Base(d)), err)
			return 1
		}
	}
	return 0
}

func buildInfo(dir, goVer, ref, commit string) (doc []byte, id string, err error) {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, "", err
	}
	m, err := manifest.DecodeSource(raw)
	if err != nil {
		return nil, "", err
	}
	if m.ID != filepath.Base(dir) {
		return nil, "", fmt.Errorf("plugin.json id %q differs from the directory name", safeID(m.ID))
	}
	meta, err := plugincheck.ReadMeta(dir)
	if err != nil {
		return nil, "", err
	}
	if meta.Origin != "first-party" && meta.Origin != "community" {
		return nil, "", fmt.Errorf("meta.json origin %q must be first-party or community", safeID(meta.Origin))
	}
	gm, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil, "", err
	}
	sdk, err := plugincheck.SDKRequire(gm)
	if err != nil {
		return nil, "", err
	}
	dg, err := digestOf(dir, goVer)
	if err != nil {
		return nil, "", err
	}
	doc, err = json.Marshal(map[string]any{
		"go": "go" + goVer, "id": m.ID, "origin": meta.Origin, "schema": plugincheck.DigestSchema,
		"sdk": sdk, "source_sha256": dg, "trinetra_commit": commit, "trinetra_ref": ref, "version": m.Version,
	})
	return append(doc, '\n'), m.ID, err
}
