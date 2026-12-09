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
	"regexp"
	"sort"
	"strings"
)

var basePaths = []string{"plugins", "capabilities", ".go-version", ".sdk-tool-version"}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func checkSHA(sha string) error {
	if !shaRe.MatchString(sha) {
		return fmt.Errorf("invalid commit id %q", sha)
	}
	return nil
}

func gitEnv() []string {
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func gitCmd(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = gitEnv()
	return cmd
}

func git(root string, args ...string) ([]byte, error) {
	cmd := gitCmd(root, args...)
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
	if err := checkSHA(sha); err != nil {
		return "", nil, err
	}
	listed, err := git(root, append([]string{"ls-tree", "--name-only", "-z", sha, "--"}, basePaths...)...)
	if err != nil {
		return "", nil, err
	}
	var present []string
	for _, p := range strings.Split(string(listed), "\x00") {
		if p != "" {
			present = append(present, p)
		}
	}
	dir, err = os.MkdirTemp("", "plugincheck-base-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	if len(present) == 0 {
		return dir, cleanup, nil
	}
	cmd := gitCmd(root, append([]string{"archive", "--format=tar", sha, "--"}, present...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if err := cmd.Start(); err != nil {
		cleanup()
		return "", nil, err
	}
	uerr := untar(dir, pipe)
	if uerr != nil {
		cmd.Process.Kill()
	}
	io.Copy(io.Discard, pipe)
	werr := cmd.Wait()
	if uerr == nil && werr != nil {
		uerr = fmt.Errorf("git archive: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	if uerr != nil {
		cleanup()
		return "", nil, uerr
	}
	return dir, cleanup, nil
}

func untar(dir string, r io.Reader) error {
	var total int64
	lr := &io.LimitedReader{R: r, N: maxArchiveBytes + 1}
	tr := tar.NewReader(lr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if lr.N <= 0 {
				return fmt.Errorf("archive exceeds %d bytes", maxArchiveBytes)
			}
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
			if h.Size > maxArchiveBytes || total+h.Size > maxArchiveBytes {
				return fmt.Errorf("archive exceeds %d bytes", maxArchiveBytes)
			}
			total += h.Size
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
			if _, err := io.Copy(f, io.LimitReader(tr, h.Size)); err != nil {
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
	if err := checkSHA(sha); err != nil {
		return nil, false, err
	}
	diff, err := git(root, append([]string{"diff", "--name-only", "--no-renames", "-z", sha, "--"}, basePaths...)...)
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
				id, _, ok := strings.Cut(strings.TrimPrefix(p, "plugins/"), "/")
				switch {
				case !ok:
					if !allowedPluginsFile(root, id) {
						all = true
					}
				case !strings.HasPrefix(id, "_"):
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

var maxArchiveBytes int64 = 256 << 20

// allowedPluginsFile reports whether plugins/name is one of the two regular files allowed beside the plugin directories.
func allowedPluginsFile(root, name string) bool {
	if name != ".DS_Store" && name != "README.md" {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "plugins", name))
	return err == nil && st.Mode().IsRegular()
}
