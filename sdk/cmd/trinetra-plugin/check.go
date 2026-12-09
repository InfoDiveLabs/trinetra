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

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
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
	all := flags.Bool("all", false, "")
	out := flags.String("out", "", "")
	sdk := flags.String("sdk-dir", "", "")
	pos, perr := parseFlags(flags, args)
	gr := cwdRoot()
	if perr == nil && !*all && !*changed {
		gr = gateRoot(pos)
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

	var dirs []string
	var root string
	var err error
	switch {
	case *all || *changed:
		if root = cwdRoot(); root == "" {
			return fail(errors.New("--all and --changed need a registry checkout (no .sdk-tool-version above the working directory)"))
		}
		if dirs, err = registryPlugins(root); err != nil {
			return fail(err)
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

	sdkAbs := ""
	if *sdk != "" {
		if sdkAbs, err = resolveSDKDir(*sdk); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stderr, sdkNote(sdkAbs))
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

	failed := false
	if baseSHA != "" {
		if msg := pinFinding(root, baseSHA); msg != "" {
			fmt.Fprintf(stdout, "registry: pin: %s\n", msg)
			failed = true
		}
	}
	var published []publishedOut
	for _, d := range dirs {
		o := plugincheck.Options{
			Registry: root, SDKDir: sdkAbs, Source: srclint.Source, Imports: srclint.Imports, Outside: srclint.Outside,
			Base: baseSHA, Out: outAbs, Stdout: stderr, Stderr: stderr,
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
		for _, f := range res.Findings {
			fmt.Fprintf(stdout, "%s: %s: %s\n", id, safeID(f.Rule), f.Msg)
			failed = true
		}
		for _, s := range res.Skipped {
			if root != "" {
				fmt.Fprintf(stdout, "%s: skipped: %s\n", id, s)
				failed = true
			} else {
				fmt.Fprintf(stderr, "note: %s: skipped %s\n", id, s)
			}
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

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// pinFinding reports a pin that is lower than the base's.
func pinFinding(root, baseSHA string) string {
	baseDir, cleanup, err := plugincheck.BaseTree(root, baseSHA)
	if err != nil {
		return ""
	}
	defer cleanup()
	bp, err := pinned(baseDir)
	if err != nil {
		return ""
	}
	hp, err := pinned(root)
	if err != nil {
		return ""
	}
	bv, err1 := semver.Parse(bp)
	hv, err2 := semver.Parse(hp)
	if err1 != nil || err2 != nil || semver.Compare(hv, bv) >= 0 {
		return ""
	}
	return fmt.Sprintf(".sdk-tool-version may not go down (%s to %s)", bp, hp)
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
		sum, _, err := fileSum(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %s\n", filepath.ToSlash(rel), sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileSum(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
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
	raw, err := os.ReadFile(filepath.Join(p.dir, "plugin.json"))
	if err != nil {
		return err
	}
	m, err := manifest.Decode(raw)
	if err != nil {
		return err
	}
	for _, b := range m.Binaries {
		sum, size, err := fileSum(filepath.Join(p.dir, filepath.FromSlash(manifest.BinaryPath(b.OS, b.Arch, m.ID))))
		if err != nil || sum != b.SHA256 || size != b.Size {
			return fmt.Errorf("%s/%s binary does not match plugin.json; it was removed", b.OS, b.Arch)
		}
	}
	contracts, _, err := capability.ReadDir(filepath.Join(p.dir, "contracts"))
	if err != nil {
		return err
	}
	return capability.CheckPins(m, contracts)
}
