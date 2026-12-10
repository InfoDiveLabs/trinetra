package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

var checkDir = plugincheck.Dir

type publishedOut struct{ id, dir, digest string }

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("check")
	base := flags.String("base", "", "")
	changed := flags.Bool("changed", false, "")
	listing := flags.Bool("list", false, "")
	all := flags.Bool("all", false, "")
	buildOnly := flags.Bool("build-only", false, "")
	out := flags.String("out", "", "")
	sdk := flags.String("sdk-dir", "", "")
	pos, perr := parseFlags(flags, args)
	findings := stdout
	if *listing {
		findings = stderr
	}
	gr := cwdRoot()
	if perr == nil && !*all && !*changed {
		gr = gateRoot(pos)
	}
	if perr == nil && *base != "" && gr != "" {
		if _, err := pinned(gr); err == nil {
			sha, err := plugincheck.ResolveBase(gr, *base)
			if err == nil {
				var msg string
				if msg, _, err = pinCheck(gr, sha); msg != "" {
					fmt.Fprintf(findings, "registry: pin: %s\n", msg)
					return 1
				}
			}
			if err != nil {
				fmt.Fprintf(stderr, "trinetra-plugin check: %v\n", err)
				return 1
			}
		}
	}
	if code, done := gate("check", args, gr, stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "check", perr)
	}
	fail := func(err error) int { return usageErr(stderr, "check", err) }
	if *changed && *base == "" {
		return fail(errors.New("--changed needs --base"))
	}
	if (*all || *changed) && (len(pos) > 0 || (*all && *changed)) {
		return fail(errors.New("--all and --changed take no plugin arguments and exclude each other"))
	}
	if *listing && !*changed {
		return fail(errors.New("--list needs --changed"))
	}
	if *listing && (*out != "" || *sdk != "" || *buildOnly) {
		return fail(errors.New("--list excludes --out, --sdk-dir and --build-only"))
	}

	failed := false
	var dirs []string
	var root string
	var err error
	switch {
	case *all || *changed:
		if root = cwdRoot(); root == "" {
			return fail(errors.New("--all and --changed need a registry checkout (no .sdk-tool-version above the working directory)"))
		}
		var bad []string
		if dirs, bad, err = registryPlugins(root); err != nil {
			return fail(err)
		}
		for _, b := range bad {
			fmt.Fprintf(findings, "registry: plugins-entry: %s\n", printable(b))
			failed = true
		}
	default:
		if dirs, err = resolveAll(pos); err != nil {
			return fail(err)
		}
		for i, d := range dirs {
			if r := rootOfDir(d); i == 0 {
				root = r
			} else if r != root {
				return fail(errors.New("the plugins belong to different registries"))
			}
		}
	}
	if root != "" {
		for _, n := range nestedConfig(root) {
			fmt.Fprintf(findings, "registry: nested-config: %s (only the registry root may hold it)\n", printable(n))
			failed = true
		}
	}

	baseSHA := ""
	if *base != "" {
		if root == "" {
			return fail(errors.New("--base needs a registry checkout"))
		}
		if baseSHA, err = plugincheck.ResolveBase(root, *base); err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin check: %v\n", err)
			return 1
		}
	}
	if *changed {
		ids, everything, err := plugincheck.Changed(root, baseSHA)
		if err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin check: %v\n", err)
			return 1
		}
		if !everything {
			picked := map[string]bool{}
			for _, id := range ids {
				picked[id] = true
			}
			var keep []string
			for _, d := range dirs {
				if picked[filepath.Base(d)] {
					keep = append(keep, d)
				}
			}
			dirs = keep
		}
		if len(dirs) == 0 {
			fmt.Fprintln(stderr, "note: no plugin changed since the base")
		}
	}
	if *listing {
		var ids []string
		for _, d := range dirs {
			id := filepath.Base(d)
			if !manifest.IDPattern.MatchString(id) {
				fmt.Fprintf(stderr, "registry: plugins-entry: plugins/%s is not a plugin id\n", safeID(id))
				failed = true
				continue
			}
			ids = append(ids, id)
		}
		if failed {
			return 1
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintln(stdout, id)
		}
		return 0
	}
	if *out != "" && len(dirs) > 1 {
		return fail(errors.New("--out takes one plugin; run one job per plugin"))
	}

	sdkAbs := ""
	if *sdk != "" {
		if sdkAbs, err = resolveSDKDir(*sdk); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stderr, sdkNote(sdkAbs))
	}
	if *buildOnly && len(dirs) > 0 {
		fmt.Fprintln(stderr, "note: build only; tests, vet and the embedded-manifest run did not run")
	}
	outAbs := ""
	if *out != "" {
		if outAbs, err = filepath.Abs(*out); err != nil {
			return fail(err)
		}
		for _, d := range dirs {
			if id := filepath.Base(d); manifest.IDPattern.MatchString(id) {
				if err := os.RemoveAll(filepath.Join(outAbs, id)); err != nil {
					fmt.Fprintf(stderr, "trinetra-plugin check: %v\n", err)
					return 1
				}
			}
		}
	}

	var published []publishedOut
	for _, d := range dirs {
		o := plugincheck.Options{
			Registry: root, SDKDir: sdkAbs, Source: srclint.Source, Imports: srclint.Imports, Outside: srclint.Outside,
			Base: baseSHA, Out: outAbs, BuildOnly: *buildOnly, Stdout: stderr, Stderr: stderr,
		}
		res, err := checkDir(d, o)
		id := safeID(filepath.Base(d))
		if err != nil {
			fmt.Fprintf(stdout, "%s: error: %v\n", id, oneLine(err.Error()))
			failed = true
			continue
		}
		if res.ID != "" {
			id = safeID(res.ID)
		}
		skipFailed := false
		for _, f := range res.Findings {
			fmt.Fprintf(stdout, "%s: %s: %s\n", id, safeID(f.Rule), f.Msg)
			failed = true
		}
		for _, n := range res.Notes {
			fmt.Fprintf(stderr, "note: %s: %s\n", id, n)
		}
		for _, s := range res.Skipped {
			if root != "" {
				fmt.Fprintf(stdout, "%s: skipped: %s\n", id, s)
				failed = true
				skipFailed = true
			} else {
				fmt.Fprintf(stderr, "note: %s: skipped %s\n", id, s)
			}
		}
		if outAbs != "" && skipFailed && manifest.IDPattern.MatchString(res.ID) {
			os.RemoveAll(filepath.Join(outAbs, res.ID))
			continue
		}
		if outAbs != "" && len(res.Findings) == 0 && manifest.IDPattern.MatchString(res.ID) {
			pdir := filepath.Join(outAbs, res.ID)
			if _, err := os.Lstat(pdir); err == nil {
				dg, err := treeDigest(pdir)
				if err != nil {
					fmt.Fprintf(stdout, "%s: output-modified: %v\n", id, err)
					os.RemoveAll(pdir)
					failed = true
					continue
				}
				published = append(published, publishedOut{res.ID, pdir, dg})
			}
		}
	}
	for _, p := range published {
		if err := reverify(p); err != nil {
			fmt.Fprintf(stdout, "%s: output-modified: %v\n", safeID(p.id), err)
			os.RemoveAll(p.dir)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// pinCheck compares the pin at the base with the head's. It returns a finding when the pin went down and an error when either pin cannot be read; a base without a pin passes.
func pinCheck(root, baseSHA string) (finding string, baseHasPin bool, err error) {
	baseDir, cleanup, err := plugincheck.BaseTree(root, baseSHA)
	if err != nil {
		return "", false, err
	}
	defer cleanup()
	if _, err := os.Lstat(filepath.Join(baseDir, ".sdk-tool-version")); errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	bp, err := pinned(baseDir)
	if err != nil {
		return "", true, fmt.Errorf("at the base: %w", err)
	}
	hp, err := pinned(root)
	if err != nil {
		return "", true, err
	}
	bv, err := semver.Parse(bp)
	if err != nil {
		return "", true, err
	}
	hv, err := semver.Parse(hp)
	if err != nil {
		return "", true, err
	}
	if semver.Compare(hv, bv) < 0 {
		return fmt.Sprintf(".sdk-tool-version may not go down (%s to %s)", bp, hp), true, nil
	}
	return "", true, nil
}

func treeDigest(root string) (string, error) {
	var names []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		names = append(names, p)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(names)
	h := sha256.New()
	for _, p := range names {
		rel, _ := filepath.Rel(root, p)
		st, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		sum, _, err := fileSum(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %s %o\n", filepath.ToSlash(rel), sum, st.Mode())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// reverify requires a published build to be unchanged since it was published and to match its plugin.json hashes.
func reverify(p publishedOut) error {
	now, err := treeDigest(p.dir)
	if err != nil {
		return err
	}
	if now != p.digest {
		return errors.New("the published build changed after it was written; it was removed")
	}
	_, err = verifyBuild(p.dir)
	return err
}
