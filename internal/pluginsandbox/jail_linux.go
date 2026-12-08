//go:build linux

package pluginsandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const (
	prSetPdeathsig  = 1
	prCapbsetDrop   = 24
	prSetNoNewPrivs = 38
	capLastCapPath  = "/proc/sys/kernel/cap_last_cap"
	fallbackLastCap = 40
	keptMountFlags  = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_NODIRATIME | syscall.MS_RELATIME
)

var (
	jailSystemDirs = []string{"/usr", "/lib", "/lib64", "/lib32", "/bin", "/sbin"}
	jailROPaths    = []string{"/etc/ssl", "/etc/ca-certificates", "/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/localtime", "/etc/passwd", "/etc/group", "/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/alternatives", "/sys"}
	jailDevices    = []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom"}
)

// Enter runs in the re-exec'd launcher child: it builds the jail described by TRINETRA_SANDBOX_SPEC and execs the plugin; it returns only on error.
func Enter() error { return enter(false) }

// EnterProbe performs every jail step except the final exec and returns nil when they all succeed.
func EnterProbe() error { return enter(true) }

func enter(probe bool) error {
	runtime.LockOSThread()
	s, err := decodeSpec()
	if err != nil {
		return err
	}
	_ = os.Unsetenv(SpecEnv)
	tok, err := os.ReadFile(s.TokenPath)
	if err != nil {
		return err
	}
	if err := buildRoot(s, tok); err != nil {
		return err
	}
	if !s.CgroupApplied {
		if err := applyRlimits(s.Limits); err != nil {
			return err
		}
	}
	if err := dropBoundingSet(); err != nil {
		return err
	}
	if !s.UserNS {
		if err := syscall.Setgroups([]int{s.SupGID}); err != nil {
			return fmt.Errorf("setgroups: %w", err)
		}
		if err := syscall.Setgid(s.GID); err != nil {
			return fmt.Errorf("setgid: %w", err)
		}
		if err := syscall.Setuid(s.UID); err != nil {
			return fmt.Errorf("setuid: %w", err)
		}
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e)
	}
	if err := InstallSeccomp(); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetPdeathsig, uintptr(syscall.SIGKILL), 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_PDEATHSIG: %w", e)
	}
	if probe {
		return nil
	}
	return syscall.Exec(s.BinPath, []string{s.BinPath}, s.Env)
}

func writeJailToken(s Spec, root string, tok []byte) error {
	dir := filepath.Join(root, filepath.Dir(JailTokenPath))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	fd, err := syscall.Open(filepath.Join(root, JailTokenPath), syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o400)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), JailTokenPath)
	defer f.Close()
	if _, err := f.Write(tok); err != nil {
		return err
	}
	if s.UserNS {
		return nil
	}
	return f.Chown(s.UID, s.GID)
}

func buildRoot(s Spec, tok []byte) error {
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	root, err := jailRootDir(s.ID)
	if err != nil {
		return err
	}
	if err := syscall.Mount("tmpfs", root, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755,size=4m"); err != nil {
		return fmt.Errorf("mount jail root: %w", err)
	}
	if err := writeJailToken(s, root, tok); err != nil {
		return fmt.Errorf("stage token: %w", err)
	}
	at := func(p string) string { return filepath.Join(root, p) }
	for _, d := range []string{"/proc", "/tmp", "/dev", "/.old"} {
		if err := os.MkdirAll(at(d), 0o755); err != nil {
			return err
		}
	}
	if err := syscall.Mount("proc", at("/proc"), "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount /proc: %w", err)
	}
	if err := syscall.Mount("tmpfs", at("/tmp"), "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=1777,size=64m"); err != nil {
		return fmt.Errorf("mount /tmp: %w", err)
	}
	if err := buildDev(root, s.GPU); err != nil {
		return err
	}
	for _, p := range jailSystemDirs {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, at(p)); err != nil {
				return err
			}
			continue
		}
		if fi.IsDir() {
			if err := bindMount(p, at(p), syscall.MS_RDONLY); err != nil {
				return err
			}
		}
	}
	for _, p := range jailROPaths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := bindMount(p, at(p), syscall.MS_RDONLY); err != nil && !(s.UserNS && p == "/sys") {
			return err
		}
	}
	if err := bindMount(s.BinPath, at(s.BinPath), syscall.MS_RDONLY); err != nil {
		return err
	}
	for _, p := range []string{s.DataDir, s.RunDir, s.HostDir} {
		if err := bindMount(p, at(p), 0); err != nil {
			return err
		}
	}
	if err := syscall.PivotRoot(root, at("/.old")); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := syscall.Chdir("/"); err != nil {
		return err
	}
	if err := syscall.Unmount("/.old", syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("detach old root: %w", err)
	}
	return os.Remove("/.old")
}

// jailRootPath is the host mountpoint of a plugin's jail root; the parent removes it with Cleanup after the plugin exits.
func jailRootPath(id string) string {
	base := "/tmp"
	if fi, err := os.Stat("/run"); err == nil && fi.IsDir() {
		base = "/run"
	}
	return filepath.Join(base, "trinetra-jail-"+id)
}

func jailRootDir(id string) (string, error) {
	dir := jailRootPath(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create jail root: %w", err)
	}
	return dir, nil
}

func buildDev(root string, gpu bool) error {
	dev := filepath.Join(root, "dev")
	if err := syscall.Mount("tmpfs", dev, "tmpfs", syscall.MS_NOSUID|syscall.MS_NOEXEC, "mode=0755,size=1m"); err != nil {
		return fmt.Errorf("mount /dev: %w", err)
	}
	nodes := append([]string(nil), jailDevices...)
	var dirs []string
	if gpu {
		if m, _ := filepath.Glob("/dev/nvidia*"); len(m) > 0 {
			nodes = append(nodes, m...)
		}
		if fi, err := os.Stat("/dev/dri"); err == nil && fi.IsDir() {
			dirs = append(dirs, "/dev/dri")
		}
	}
	for _, n := range nodes {
		fi, err := os.Stat(n)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			dirs = append(dirs, n)
			continue
		}
		if err := bindNode(n, filepath.Join(root, n), false); err != nil {
			return err
		}
	}
	for _, d := range dirs {
		if err := bindNode(d, filepath.Join(root, d), true); err != nil {
			return err
		}
	}
	for link, target := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		if err := os.Symlink(target, filepath.Join(dev, link)); err != nil {
			return err
		}
	}
	return nil
}

func bindNode(src, dst string, dir bool) error {
	if err := ensureMountPoint(dst, dir); err != nil {
		return err
	}
	flags := uintptr(syscall.MS_BIND)
	if dir {
		flags |= syscall.MS_REC
	}
	if err := syscall.Mount(src, dst, "", flags, ""); err != nil {
		return fmt.Errorf("bind %s: %w", src, err)
	}
	return nil
}

func ensureMountPoint(dst string, dir bool) error {
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if dir {
		return os.Mkdir(dst, 0o755)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// bindMount bind-mounts src at dst and remounts it with extra flags, preserving the source's locked flags and adding nosuid and nodev.
func bindMount(src, dst string, extra uintptr) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := ensureMountPoint(dst, fi.IsDir()); err != nil {
		return err
	}
	if err := syscall.Mount(src, dst, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s: %w", src, err)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dst, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", dst, err)
	}
	flags := uintptr(syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_NOSUID|syscall.MS_NODEV) | extra | (uintptr(st.Flags) & keptMountFlags)
	if err := syscall.Mount("", dst, "", flags, ""); err != nil {
		return fmt.Errorf("remount %s: %w", src, err)
	}
	return nil
}

func applyRlimits(lim pluginrt.Limits) error {
	rls, err := pluginrt.Rlimits(lim)
	if err != nil {
		return err
	}
	for _, r := range rls {
		cur, max := r.Cur, r.Max
		if r.Resource == rlimitNproc {
			cur, max = uint64(lim.TasksMax), uint64(lim.TasksMax)
		}
		if err := syscall.Setrlimit(r.Resource, &syscall.Rlimit{Cur: cur, Max: max}); err != nil {
			return fmt.Errorf("setrlimit %d: %w", r.Resource, err)
		}
	}
	return nil
}

const rlimitNproc = 6

func dropBoundingSet() error {
	last := fallbackLastCap
	if b, err := os.ReadFile(capLastCapPath); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			last = n
		}
	}
	for c := 0; c <= last; c++ {
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapbsetDrop, uintptr(c), 0, 0, 0, 0); e != 0 && e != syscall.EINVAL {
			return fmt.Errorf("PR_CAPBSET_DROP %d: %w", c, e)
		}
	}
	return nil
}
