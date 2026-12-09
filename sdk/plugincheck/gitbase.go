package plugincheck

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

var basePaths = []string{"plugins", "capabilities", ".go-version", ".sdk-tool-version"}

func git(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ResolveBase returns the merge base of ref and HEAD.
func ResolveBase(root, ref string) (string, error) {
	out, err := git(root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	out, err = git(root, "merge-base", strings.TrimSpace(string(out)), "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// BaseTree unpacks the checked sources of sha into a temporary directory.
func BaseTree(root, sha string) (dir string, cleanup func(), err error) {
	args := append([]string{"archive", "--format=tar", sha, "--"}, basePaths...)
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return "", nil, fmt.Errorf("git archive: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	dir, err = os.MkdirTemp("", "plugincheck-base-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	if err := untar(dir, bytes.NewReader(data)); err != nil {
		cleanup()
		return "", nil, err
	}
	return dir, cleanup, nil
}

func untar(dir string, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name := filepath.ToSlash(h.Name)
		if path.IsAbs(name) || filepath.IsAbs(h.Name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") || strings.HasSuffix(name, "/..") {
			return fmt.Errorf("archive path %q escapes the directory", h.Name)
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o100 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		default:
			// symlinks and other entries are not materialised
		}
	}
}

// Changed lists plugin ids whose directory differs from sha, and whether a shared input differs.
func Changed(root, sha string) (ids []string, all bool, err error) {
	diff, err := git(root, append([]string{"diff", "--name-only", "-z", sha, "--"}, basePaths...)...)
	if err != nil {
		return nil, false, err
	}
	untracked, err := git(root, append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, basePaths...)...)
	if err != nil {
		return nil, false, err
	}
	seen := map[string]bool{}
	for _, list := range [][]byte{diff, untracked} {
		for _, p := range strings.Split(string(list), "\x00") {
			switch {
			case p == "":
			case strings.HasPrefix(p, "plugins/"):
				if id, _, ok := strings.Cut(strings.TrimPrefix(p, "plugins/"), "/"); ok && !strings.HasPrefix(id, "_") {
					seen[id] = true
				}
			default:
				all = true
			}
		}
	}
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, all, nil
}
