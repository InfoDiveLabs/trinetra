// Package hostlog decides which host log files a plugin may read and opens them without following symlinks.
package hostlog

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrNotGranted is the one refusal for a path the grant does not cover, whether it is unmatched, outside the roots or denied.
var ErrNotGranted = errors.New("path is not covered by the log files granted to this plugin")

// ErrUnsupported is returned where symlink-safe opens are not implemented.
var ErrUnsupported = errors.New("host log files are not supported on this platform")

// ErrNotRegular is returned for a FIFO, socket, device or directory.
var ErrNotRegular = errors.New("not a regular file")

// ErrHardLinked is returned for a file with more than one hard link.
var ErrHardLinked = errors.New("log file is hard-linked")

var (
	deniedFilePrefixes = []string{"auth.log", "secure", "btmp", "wtmp", "sudo.log"}
	deniedFileNames    = []string{"lastlog", "faillog", "tallylog"}
	deniedDirs         = []string{"audit", "journal", "private", "sudo-io", "sssd"}
)

// Policy is the granted patterns and the admin's roots a read is checked against.
type Policy struct {
	Patterns, Roots []string
}

func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// Allows reports whether path is a clean absolute path matching a granted pattern, inside a root and not denied under any root holding it.
func (p Policy) Allows(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return ErrNotGranted
	}
	dir, base := filepath.Split(path)
	dir = filepath.Clean(dir)
	matched := false
	for _, pat := range p.Patterns {
		pdir, pbase := filepath.Split(pat)
		if filepath.Clean(pdir) != dir {
			continue
		}
		if ok, err := filepath.Match(pbase, base); err == nil && ok {
			matched = true
			break
		}
	}
	if !matched {
		return ErrNotGranted
	}
	inRoot := false
	for _, r := range p.Roots {
		if within(r, dir) {
			inRoot = true
			if Denied(r, path) {
				return ErrNotGranted
			}
		}
	}
	if !inRoot {
		return ErrNotGranted
	}
	return nil
}

// Denied reports whether path is a name the built-in deny list withholds, relative to root; a path outside root is denied.
func Denied(root, path string) bool {
	if !within(root, path) || path == root {
		return true
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(path, root), "/")
	first, _, nested := strings.Cut(rel, "/")
	for _, d := range deniedDirs {
		if first == d {
			return true
		}
	}
	if nested {
		return false
	}
	for _, n := range deniedFileNames {
		if first == n {
			return true
		}
	}
	for _, pre := range deniedFilePrefixes {
		if strings.HasPrefix(first, pre) {
			return true
		}
	}
	return false
}

// PatternAllowed is the install-time check: the pattern's literal directory is inside a root and not inside a denied directory.
func PatternAllowed(pattern string, roots []string) error {
	dir := filepath.Dir(pattern)
	inRoot := false
	for _, r := range roots {
		if !within(r, dir) {
			continue
		}
		inRoot = true
		rel := strings.TrimPrefix(strings.TrimPrefix(dir, r), "/")
		first, _, _ := strings.Cut(rel, "/")
		for _, d := range deniedDirs {
			if first == d {
				return fmt.Errorf("log_files pattern %q is inside %s, a denied directory", pattern, filepath.Join(r, d))
			}
		}
	}
	if !inRoot {
		return fmt.Errorf("log_files pattern %q is outside this host's log roots (%s); an admin can add its directory to plugins.log_roots", pattern, strings.Join(roots, ", "))
	}
	return nil
}
