//go:build linux

package pluginsandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// PrepareDirs creates the plugin's data and run dirs and gives them to Spec.UID. Dirs still owned by the legacy shared user are migrated once (children first, the top dir last, so its owner marks completion).
func PrepareDirs(s Spec) error {
	for _, d := range []string{s.DataDir, s.RunDir} {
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
		if int(st.Uid) == s.UID && int(st.Gid) == s.GID {
			continue
		}
		if old, ok := legacyUID(); ok && int(st.Uid) == old {
			killUIDProcesses("/proc", old)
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

func killUIDProcesses(procRoot string, uid int) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if info, err := e.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
}

// migrateTree chowns a plugin-controlled tree without ever following a symlink: every step is relative to an O_NOFOLLOW directory descriptor, hard-linked files and other filesystems are skipped.
func migrateTree(root string, uid, gid int) error {
	fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return err
	}
	err = migrateDir(fd, st.Dev, uid, gid)
	if err == nil {
		err = syscall.Fchown(fd, uid, gid)
	}
	syscall.Close(fd)
	return err
}

// migrateDir chowns the entries below dirfd; the caller keeps ownership of dirfd.
func migrateDir(dirfd int, dev uint64, uid, gid int) error {
	dup, err := syscall.Dup(dirfd)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(dup), "dir")
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		var st syscall.Stat_t
		if err := syscall.Fstatat(dirfd, name, &st, atSymlinkNoFollow); err != nil {
			continue
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			if uint64(st.Dev) != dev {
				continue
			}
			sub, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				continue
			}
			var sst syscall.Stat_t
			if err := syscall.Fstat(sub, &sst); err != nil || sst.Ino != st.Ino || sst.Dev != st.Dev {
				syscall.Close(sub)
				continue
			}
			err = migrateDir(sub, dev, uid, gid)
			syscall.Close(sub)
			if err != nil {
				return err
			}
			if err := syscall.Fchownat(dirfd, name, uid, gid, atSymlinkNoFollow); err != nil {
				return err
			}
		case syscall.S_IFREG:
			if st.Nlink > 1 {
				continue
			}
			if err := syscall.Fchownat(dirfd, name, uid, gid, atSymlinkNoFollow); err != nil {
				return err
			}
		default:
			if err := syscall.Fchownat(dirfd, name, uid, gid, atSymlinkNoFollow); err != nil {
				return err
			}
		}
	}
	return nil
}

const atSymlinkNoFollow = 0x100
