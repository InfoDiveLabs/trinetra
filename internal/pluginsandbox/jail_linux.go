//go:build linux

package pluginsandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const (
	prSetPdeathsig     = 1
	prCapbsetDrop      = 24
	prSetSecurebits    = 28
	prSetNoNewPrivs    = 38
	prCapAmbient       = 47
	capAmbientClearAll = 4
	capLastCapPath     = "/proc/sys/kernel/cap_last_cap"
	fallbackLastCap    = 40

	// SECBIT_NOROOT|NOROOT_LOCKED|NO_SETUID_FIXUP|NO_SETUID_FIXUP_LOCKED|KEEP_CAPS_LOCKED
	securebits = 1 | 2 | 4 | 8 | 32

	capVersion3 = 0x20080522

	sysCloseRange     = 436
	closeRangeCloexec = 4

	// parentFD is the read end of the pipe whose write end the daemon holds; EOF on it means the daemon is gone.
	parentFD = 3

	stRdonly, stNosuid, stNodev, stNoexec, stNoatime, stNodiratime, stRelatime = 1, 2, 4, 8, 0x400, 0x800, 0x1000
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
	if err := applyRlimits(s.Limits, s.CgroupApplied, s.UserNS); err != nil {
		return err
	}
	if err := dropBoundingSet(); err != nil {
		return err
	}
	_, _, _ = syscall.RawSyscall6(syscall.SYS_PRCTL, prSetSecurebits, securebits, 0, 0, 0, 0)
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
	if err := dropAllCapabilities(); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e)
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetPdeathsig, uintptr(syscall.SIGKILL), 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_PDEATHSIG: %w", e)
	}
	if err := parentAlive(); err != nil {
		return err
	}
	if err := closeInheritedFDs(); err != nil {
		return err
	}
	if err := jailLandlock(s); err != nil {
		return err
	}
	if err := InstallSeccomp(); err != nil {
		return err
	}
	if probe {
		return nil
	}
	return syscall.Exec(s.BinPath, []string{s.BinPath}, s.Env)
}

// parentAlive fails when the daemon's end of the launch pipe is already closed, which covers the window in which setuid cleared parent-death.
func parentAlive() error {
	type pollFD struct {
		fd      int32
		events  int16
		revents int16
	}
	p := pollFD{fd: parentFD}
	ts := syscall.Timespec{}
	n, _, e := syscall.RawSyscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if e != 0 {
		return fmt.Errorf("poll launch pipe: %w", e)
	}
	if n > 0 && p.revents&(0x10|0x8|0x20) != 0 {
		return fmt.Errorf("daemon exited during launch")
	}
	return nil
}

// closeInheritedFDs marks every descriptor above stderr close-on-exec so the plugin sees only 0, 1 and 2; it fails when neither close_range nor /proc/self/fd works.
func closeInheritedFDs() error {
	if _, _, e := syscall.RawSyscall(sysCloseRange, 3, 0xffffffff, closeRangeCloexec); e == 0 {
		return nil
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("cannot close inherited descriptors: %w", err)
	}
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > 2 {
			syscall.CloseOnExec(n)
		}
	}
	return nil
}

// dropAllCapabilities clears the ambient set and zeroes effective, permitted and inheritable.
func dropAllCapabilities() error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, capAmbientClearAll, 0, 0, 0, 0); e != 0 && e != syscall.EINVAL {
		return fmt.Errorf("clear ambient capabilities: %w", e)
	}
	hdr := struct {
		version uint32
		pid     int32
	}{version: capVersion3}
	var data [2]struct{ effective, permitted, inheritable uint32 }
	if _, _, e := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return fmt.Errorf("capset: %w", e)
	}
	return nil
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
	root := s.RootDir
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return fmt.Errorf("jail root %q is not a directory", root)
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
	for _, p := range []string{"/proc/sys", "/proc/sysrq-trigger"} {
		if err := bindMount(at(p), at(p), syscall.MS_RDONLY); err != nil {
			return fmt.Errorf("make %s read-only: %w", p, err)
		}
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
			bind := bindTree
			if !s.UserNS {
				bind = func(src, dst string) error { return bindMount(src, dst, syscall.MS_RDONLY) }
			}
			if err := bind(p, at(p)); err != nil {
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
	hidden, err := hideLibDir(s, at)
	if err != nil {
		return err
	}
	if err := bindMount(s.BinPath, at(s.BinPath), syscall.MS_RDONLY); err != nil {
		return err
	}
	if hidden != "" {
		if err := syscall.Mount("", hidden, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
			return fmt.Errorf("remount plugin library dir read-only: %w", err)
		}
	}
	if err := bindMount(s.HostDir, at(s.HostDir), syscall.MS_RDONLY); err != nil {
		return err
	}
	for _, p := range []string{s.DataDir, s.RunDir} {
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

// hideLibDir mounts an empty tmpfs over the visible part of the plugin library dir, so only the plugin's own binary (bound next) shows through a bound /usr. It returns the mountpoint to remount read-only afterwards, or "" when the dir is not under a system dir.
func hideLibDir(s Spec, at func(string) string) (string, error) {
	if s.LibDir == "" {
		return "", nil
	}
	under := false
	for _, d := range jailSystemDirs {
		if strings.HasPrefix(s.LibDir+"/", d+"/") {
			under = true
		}
	}
	if !under {
		return "", nil
	}
	anc := s.LibDir
	for anc != "/" {
		if _, err := os.Lstat(at(anc)); err == nil {
			break
		}
		anc = filepath.Dir(anc)
	}
	for _, d := range jailSystemDirs {
		if anc == d {
			return "", fmt.Errorf("plugin library dir %s is not present in the jail", s.LibDir)
		}
	}
	if err := syscall.Mount("tmpfs", at(anc), "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "mode=0755,size=64k"); err != nil {
		return "", fmt.Errorf("hide plugin library dir: %w", err)
	}
	return at(anc), nil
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
	return remountBind(dst, syscall.MS_NOSUID|syscall.MS_NOEXEC)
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

// bindMount bind-mounts src at dst and remounts it nosuid and nodev plus extra flags, keeping the source's own mount flags.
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
	return remountBind(dst, syscall.MS_NOSUID|syscall.MS_NODEV|extra)
}

// bindTree binds the directory src at dst with every mount below it and fails unless each of them ends up read-only, nosuid and nodev.
func bindTree(src, dst string) error {
	if err := ensureMountPoint(dst, true); err != nil {
		return err
	}
	if err := syscall.Mount(src, dst, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("bind %s: %w", src, err)
	}
	canon, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return err
	}
	if setattrRecursive(canon, mountAttrRdonly|mountAttrNosuid|mountAttrNodev) != nil {
		mi, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			return fmt.Errorf("read mountinfo: %w", err)
		}
		for _, m := range mountsUnder(string(mi), canon) {
			if err := remountBind(m.path, syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV); err != nil {
				return err
			}
		}
	}
	mi, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read mountinfo: %w", err)
	}
	return checkTree(string(mi), canon)
}

const (
	sysMountSetattr                                  = 442
	atRecursive                                      = 0x8000
	mountAttrRdonly, mountAttrNosuid, mountAttrNodev = 1, 2, 4
)

// setattrRecursive sets attr on path and every mount below it with mount_setattr(2), which Linux 5.12 added.
var setattrRecursive = func(path string, attr uint64) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	a := struct{ set, clr, propagation, userns uint64 }{set: attr}
	atFDCWD := -100
	if _, _, e := syscall.Syscall6(sysMountSetattr, uintptr(atFDCWD), uintptr(unsafe.Pointer(p)), atRecursive, uintptr(unsafe.Pointer(&a)), unsafe.Sizeof(a), 0); e != 0 {
		return e
	}
	return nil
}

type mountEntry struct{ path, opts string }

// mountsUnder lists the mounts in mountinfo at or below dir, with their per-mount options, parents first.
func mountsUnder(mountinfo, dir string) []mountEntry {
	var out []mountEntry
	for _, l := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(l)
		if len(f) < 6 {
			continue
		}
		if mp := unescapeMountinfo(f[4]); mp == dir || strings.HasPrefix(mp, dir+"/") {
			out = append(out, mountEntry{mp, f[5]})
		}
	}
	return out
}

// statfsMountFlags maps statfs f_flags (ST_*) to mount(2) flags (MS_*).
func statfsMountFlags(f int64) uintptr {
	var m uintptr
	for st, ms := range map[int64]uintptr{
		stRdonly: syscall.MS_RDONLY, stNosuid: syscall.MS_NOSUID, stNodev: syscall.MS_NODEV, stNoexec: syscall.MS_NOEXEC,
		stNoatime: syscall.MS_NOATIME, stNodiratime: syscall.MS_NODIRATIME, stRelatime: syscall.MS_RELATIME,
	} {
		if f&st != 0 {
			m |= ms
		}
	}
	return m
}

func remountBind(dst string, flags uintptr) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dst, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", dst, err)
	}
	if err := syscall.Mount("", dst, "", syscall.MS_BIND|syscall.MS_REMOUNT|flags|statfsMountFlags(int64(st.Flags)), ""); err != nil {
		return fmt.Errorf("remount %s: %w", dst, err)
	}
	return nil
}

func applyRlimits(lim pluginrt.Limits, cgroup, userns bool) error {
	rls, err := pluginrt.Rlimits(lim)
	if err != nil {
		return err
	}
	for _, r := range rls {
		cur, max := r.Cur, r.Max
		switch r.Resource {
		case syscall.RLIMIT_DATA:
			if cgroup {
				continue
			}
		case rlimitNproc:
			if cgroup || userns {
				continue
			}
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

// unescapeMountinfo undoes the octal escapes /proc/self/mountinfo uses in paths.
func unescapeMountinfo(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// checkTree fails unless mountinfo has a mount at dst and every mount at or below dst is read-only, nosuid and nodev.
func checkTree(mountinfo, dst string) error {
	ms := mountsUnder(mountinfo, dst)
	if !slices.ContainsFunc(ms, func(m mountEntry) bool { return m.path == dst }) {
		return fmt.Errorf("no mount at %s in mountinfo; cannot check its flags", dst)
	}
	for _, m := range ms {
		opts := strings.Split(m.opts, ",")
		if !slices.Contains(opts, "ro") || !slices.Contains(opts, "nosuid") || !slices.Contains(opts, "nodev") {
			return fmt.Errorf("%s is mounted %s in the jail, not read-only, nosuid and nodev", m.path, m.opts)
		}
	}
	return nil
}
