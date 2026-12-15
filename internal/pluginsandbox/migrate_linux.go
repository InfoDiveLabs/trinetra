//go:build linux

package pluginsandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// PrepareDirs creates the plugin's data and run dirs and the shared jail root dir, and gives the plugin dirs to Spec.UID. Dirs still owned by the legacy shared user are migrated once (children first, the top dir last, so its owner marks completion); a dir already owned by Spec.UID is left alone.
func PrepareDirs(s Spec) error {
	if err := prepareRootDir(s.RootDir); err != nil {
		return err
	}
	for _, d := range []string{s.DataDir, s.RunDir} {
		reclaimed := false
		if d == s.DataDir && !s.UserNS {
			var err error
			if reclaimed, err = reclaimPrivateStateDir(d); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Dir(d), 0o711); err != nil {
			return err
		}
		if s.UserNS {
			continue
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if reclaimed {
			if err := migrateTree(d, s.UID, s.GID); err != nil {
				return fmt.Errorf("migrate %s: %w", d, err)
			}
			continue
		}
		if int(st.Uid) == s.UID && int(st.Gid) == s.GID {
			continue
		}
		if old, ok := legacyUID(); ok && old > 0 && int(st.Uid) == old {
			if err := killLegacyProcesses("/proc", old, filepath.Join(s.LibDir, s.ID)); err != nil {
				return err
			}
			if err := migrateTree(d, s.UID, s.GID); err != nil {
				return fmt.Errorf("migrate %s: %w", d, err)
			}
			continue
		}
		if st.Uid >= UIDMin && st.Uid <= UIDMax {
			if err := migrateTree(d, s.UID, s.GID); err != nil {
				return fmt.Errorf("migrate %s: %w", d, err)
			}
			continue
		}
		if err := os.Lchown(d, s.UID, s.GID); err != nil {
			return err
		}
	}
	return nil
}

// reclaimPrivateStateDir moves a state dir that systemd DynamicUser left in <parent of parent>/private back over its symlink, so a plugin keeps its data across a fall back from the systemd tier; any other symlink is left for the caller to refuse.
func reclaimPrivateStateDir(d string) (bool, error) {
	fi, err := os.Lstat(d)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false, nil
	}
	target, err := os.Readlink(d)
	if err != nil {
		return false, err
	}
	parent := filepath.Dir(d)
	private := filepath.Join(filepath.Dir(parent), "private")
	real := filepath.Join(private, filepath.Base(parent), filepath.Base(d))
	if !filepath.IsAbs(target) {
		target = filepath.Join(parent, target)
	}
	if filepath.Clean(target) != real {
		return false, nil
	}
	for i, p := range []string{private, filepath.Dir(real), real} {
		fi, err := os.Lstat(p)
		if err != nil {
			return false, err
		}
		if !fi.IsDir() {
			return false, fmt.Errorf("%s is not a directory", p)
		}
		if i == 0 && fi.Sys().(*syscall.Stat_t).Uid != 0 {
			return false, fmt.Errorf("%s is not owned by root", p)
		}
	}
	if err := os.Remove(d); err != nil {
		return false, err
	}
	if err := os.Rename(real, d); err != nil {
		_ = os.Symlink(target, d)
		return false, fmt.Errorf("move %s back from %s: %w", d, private, err)
	}
	return true, nil
}

// prepareRootDir makes sure the jail root mountpoint exists as an empty directory owned by the caller and closed to others; the launcher mounts its tmpfs on it inside a private mount namespace, so nothing persists on the host.
func prepareRootDir(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("jail root dir %q must be an absolute path", dir)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("jail root dir %s must be a directory owned by uid %d with mode 0700", dir, os.Geteuid())
	}
	return nil
}

// migrateHook runs between opening an entry and chowning it; tests use it to swap the name for another file.
var migrateHook func(dirfd int, name string)

// migrateTree chowns a plugin-controlled tree without ever following a symlink: every entry is opened O_PATH|O_NOFOLLOW relative to its parent descriptor and chowned through that descriptor, hard-linked files and other filesystems are skipped.
func migrateTree(root string, uid, gid int) error {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if err := migrateDir(fd, uint64(st.Dev), uid, gid); err != nil {
		return err
	}
	if err := syscall.Fchown(fd, uid, gid); err != nil {
		return err
	}
	return syscall.Fchmod(fd, 0o700)
}

// migrateDir chowns the entries below dirfd; the caller keeps ownership of dirfd.
func migrateDir(dirfd int, dev uint64, uid, gid int) error {
	dup, err := syscall.Dup(dirfd)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(dup), "dir")
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := migrateEntry(dirfd, name, dev, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func migrateEntry(dirfd int, name string, dev uint64, uid, gid int) error {
	fd, err := syscall.Openat(dirfd, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if err == syscall.ENOENT {
			return nil
		}
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if uint64(st.Dev) != dev {
		return nil
	}
	if migrateHook != nil {
		migrateHook(dirfd, name)
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		sub, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open dir %s: %w", name, err)
		}
		defer syscall.Close(sub)
		var sst syscall.Stat_t
		if err := syscall.Fstat(sub, &sst); err != nil {
			return err
		}
		if sst.Ino != st.Ino || sst.Dev != st.Dev {
			return fmt.Errorf("%s changed during migration", name)
		}
		if err := migrateDir(sub, dev, uid, gid); err != nil {
			return err
		}
		return syscall.Fchown(sub, uid, gid)
	case syscall.S_IFREG:
		if st.Nlink > 1 {
			return nil
		}
	}
	return syscall.Fchownat(fd, "", uid, gid, atEmptyPath)
}

const atEmptyPath = 0x1000
