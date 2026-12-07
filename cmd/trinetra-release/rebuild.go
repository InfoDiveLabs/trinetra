package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/releasebuild"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

var tagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)

// rebuildRelease builds the release artifacts from tag in a clean temporary
// clone and returns the directory holding them, the Go toolchain used, and a
// cleanup func. It is a variable so tests do not compile nine binaries.
var rebuildRelease = rebuildFromTag

func defaultSource(repo string) string {
	return "https://github.com/" + repo + ".git"
}

func rebuildFromTag(source, tag string) (string, string, func(), error) {
	if !tagPattern.MatchString(tag) {
		return "", "", nil, fmt.Errorf("tag %q is not vX.Y.Z(-pre)", tag)
	}
	tmp, err := os.MkdirTemp("", "trinetra-rebuild-")
	if err != nil {
		return "", "", nil, err
	}
	cleanup := func() { os.RemoveAll(tmp) }
	fail := func(err error) (string, string, func(), error) {
		cleanup()
		return "", "", nil, err
	}
	src := filepath.Join(tmp, "src")
	clone := exec.Command("git", "clone", "--quiet", "--depth", "1", "--branch", tag, "--", source, src)
	clone.Stdout, clone.Stderr = os.Stdout, os.Stderr
	if err := clone.Run(); err != nil {
		return fail(fmt.Errorf("clone %s at %s: %w", source, tag, err))
	}
	mod, err := os.ReadFile(filepath.Join(src, "go.mod"))
	if err != nil {
		return fail(err)
	}
	toolchain, err := releasebuild.Toolchain(mod)
	if err != nil {
		return fail(err)
	}
	out := filepath.Join(tmp, "out")
	if err := releasebuild.Build(src, out, tag, true, toolchain); err != nil {
		return fail(err)
	}
	return out, toolchain, cleanup, nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// verifyRebuild compares every release target rebuilt in dir against the
// manifest entries about to be co-signed. It returns a per-file table and an
// error unless every target matches in size and sha256 and the manifest lists
// nothing the rebuild did not cover.
func verifyRebuild(m update.Manifest, dir string) (string, error) {
	var b strings.Builder
	bad := 0
	known := map[string]bool{}
	entries := map[string]update.File{}
	for _, f := range m.Files {
		entries[f.Name] = f
	}
	for _, t := range releasebuild.Targets() {
		name := t.Name()
		known[name] = true
		e, inManifest := entries[name]
		got, size, err := fileSHA256(filepath.Join(dir, name))
		switch {
		case !inManifest:
			fmt.Fprintf(&b, "  MISSING   %-26s not in manifest\n", name)
			bad++
		case err != nil:
			fmt.Fprintf(&b, "  MISSING   %-26s not rebuilt: %v\n", name, err)
			bad++
		case !strings.EqualFold(got, e.SHA256) || size != e.Size:
			fmt.Fprintf(&b, "  MISMATCH  %-26s manifest %s (%d bytes), rebuilt %s (%d bytes)\n", name, e.SHA256, e.Size, got, size)
			bad++
		default:
			fmt.Fprintf(&b, "  match     %-26s %s\n", name, got)
		}
	}
	for _, f := range m.Files {
		if !known[f.Name] {
			fmt.Fprintf(&b, "  UNVERIFIED %-25s listed in manifest but not a release target\n", f.Name)
			bad++
		}
	}
	if bad > 0 {
		return b.String(), fmt.Errorf("%d file(s) did not verify", bad)
	}
	return b.String(), nil
}

// runRebuildCheck rebuilds tag from source and refuses unless every artifact
// matches the manifest.
func runRebuildCheck(w io.Writer, m update.Manifest, tag, source string) error {
	fmt.Fprintf(w, "rebuilding %s from %s (this compiles 9 binaries)\n", tag, source)
	dir, toolchain, cleanup, err := rebuildRelease(source, tag)
	if err != nil {
		return fmt.Errorf("refusing to co-sign: rebuild failed: %w", err)
	}
	defer cleanup()
	table, verr := verifyRebuild(m, dir)
	fmt.Fprintf(w, "rebuild check (toolchain %s):\n%s", toolchain, table)
	if verr != nil {
		return fmt.Errorf("refusing to co-sign: rebuild does not match the manifest: %w", verr)
	}
	fmt.Fprintln(w, "rebuild: all 9 binaries reproduce the manifest")
	return nil
}

// splitRebuildFlags removes --rebuild and --source from args and returns the rest.
func splitRebuildFlags(args []string) (rebuild bool, source string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--rebuild" || a == "-rebuild":
			rebuild = true
		case a == "--source" || a == "-source":
			i++
			if i >= len(args) {
				return false, "", nil, errors.New("cosign: --source requires a value")
			}
			source = args[i]
		case strings.HasPrefix(a, "--source="):
			source = strings.TrimPrefix(a, "--source=")
		default:
			rest = append(rest, a)
		}
	}
	if source != "" && !rebuild {
		return false, "", nil, errors.New("cosign: --source only applies with --rebuild")
	}
	return rebuild, source, rest, nil
}

// cmdBuild implements: build --out DIR --version vX.Y.Z [--dev] [--src DIR] [--toolchain goX.Y.Z]
func cmdBuild(args []string) error {
	fs := newFlagSet("build")
	out := fs.String("out", "dist", "output directory")
	version := fs.String("version", "", "version stamped into the binaries (e.g. v1.2.3)")
	dev := fs.Bool("dev", false, "unstripped debug build (beta/dev)")
	src := fs.String("src", ".", "source tree")
	toolchain := fs.String("toolchain", "", "pin GOTOOLCHAIN (default: ambient)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version == "" {
		return errors.New("build: --version is required")
	}
	return releasebuild.Build(*src, *out, *version, !*dev, *toolchain)
}
