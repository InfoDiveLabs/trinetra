//go:build linux

package hostlog

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// walkHook is called for every directory walk; tests count them.
var walkHook func()

const (
	oPath    = 0x200000
	maxNames = 4096
)

func openat(dirfd int, name string, flags int) (int, error) {
	for {
		fd, err := syscall.Openat(dirfd, name, flags, 0)
		if err != syscall.EINTR {
			return fd, err
		}
	}
}

// walkDir returns an O_PATH descriptor for dir, which must be clean and absolute, opened one component at a time without following symlinks.
func walkDir(dir string) (int, error) {
	if walkHook != nil {
		walkHook()
	}
	fd, err := openat(-1, "/", oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC)
	if err != nil {
		return -1, err
	}
	for _, comp := range strings.Split(strings.Trim(dir, "/"), "/") {
		if comp == "" {
			continue
		}
		next, err := openat(fd, comp, oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC)
		syscall.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

func openFinal(dirfd int, base, name string) (*os.File, os.FileInfo, error) {
	fd, err := openat(dirfd, base, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC)
	if err != nil {
		return nil, nil, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, nil, err
	}
	switch {
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		syscall.Close(fd)
		return nil, nil, ErrNotRegular
	case st.Nlink != 1:
		syscall.Close(fd)
		return nil, nil, ErrHardLinked
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd)
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// Open opens path for reading when p allows it: no symlink on the way is followed, and the file must be regular with a single hard link.
func Open(p Policy, path string) (*os.File, os.FileInfo, error) {
	if err := p.Allows(path); err != nil {
		return nil, nil, err
	}
	dir, base := filepath.Split(path)
	dirfd, err := walkDir(filepath.Clean(dir))
	if err != nil {
		return nil, nil, err
	}
	defer syscall.Close(dirfd)
	return openFinal(dirfd, base, path)
}

// readNames lists the entries of the directory behind the O_PATH descriptor pfd, up to maxNames.
func readNames(pfd int) (names []string, more bool, err error) {
	fd, err := openat(pfd, ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC)
	if err != nil {
		return nil, false, err
	}
	defer syscall.Close(fd)
	buf := make([]byte, 16<<10)
	for {
		n, err := syscall.ReadDirent(fd, buf)
		if err != nil {
			return names, false, err
		}
		if n <= 0 {
			return names, false, nil
		}
		_, _, names = syscall.ParseDirent(buf[:n], -1, names)
		if len(names) > maxNames {
			return names[:maxNames], true, nil
		}
	}
}

// List returns up to max files matching p's patterns that Open would accept, sorted by path, and whether more exist.
// Each pattern directory is walked once; its candidates are opened relative to that descriptor.
func List(p Policy, max int) ([]protocol.LogFileInfo, bool, error) {
	dirfds := map[string]int{}
	defer func() {
		for _, fd := range dirfds {
			syscall.Close(fd)
		}
	}()
	cands := map[string]string{}
	truncated := false
	var firstErr error
	for _, pat := range p.Patterns {
		dir := filepath.Dir(pat)
		if _, done := dirfds[dir]; done {
			continue
		}
		fd, err := walkDir(dir)
		if err != nil {
			if err != syscall.ENOENT && err != syscall.ENOTDIR && err != syscall.ELOOP && firstErr == nil {
				firstErr = err
			}
			continue
		}
		dirfds[dir] = fd
		names, more, err := readNames(fd)
		if err != nil && len(names) == 0 && firstErr == nil {
			firstErr = err
		}
		truncated = truncated || more
		for _, n := range names {
			if full := filepath.Join(dir, n); p.Allows(full) == nil {
				cands[full] = dir
			}
		}
	}
	paths := make([]string, 0, len(cands))
	for c := range cands {
		paths = append(paths, c)
	}
	sort.Strings(paths)
	var out []protocol.LogFileInfo
	for _, path := range paths {
		f, fi, err := openFinal(dirfds[cands[path]], filepath.Base(path), path)
		if err != nil {
			continue
		}
		f.Close()
		if len(out) == max {
			return out, true, nil
		}
		out = append(out, protocol.LogFileInfo{Path: path, Size: fi.Size(), ModTime: fi.ModTime().Unix(), ID: FileID(fi)})
	}
	if len(out) == 0 && firstErr != nil {
		return nil, false, firstErr
	}
	return out, truncated, nil
}
