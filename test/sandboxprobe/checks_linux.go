//go:build linux

package main

import (
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/probekit"
)

const (
	otherID = "probedummy"
	logFile = "/var/log/trinetra-probe/a.log"
)

func collect(p *pluginsdk.Plugin, dir string) map[string]bool {
	r := map[string]bool{
		"other_data":        !readable(otherDataPaths()...),
		"other_token":       !readable(otherTokenPaths()...),
		"other_bins":        !readable(otherBinPaths()...),
		"shadow":            !readable("/etc/shadow", "/etc/gshadow"),
		"state_dir":         !stateReadable(),
		"usr_write":         !writable("/usr/sandboxprobe-w", "/usr/bin/sandboxprobe-w", "/usr/lib/sandboxprobe-w", "/etc/sandboxprobe-w"),
		"host_pids":         len(foreignPIDs()) == 0,
		"signal_daemon":     !canSignal(),
		"net_dial":          !dials("1.1.1.1:443"),
		"net_bind":          !binds("127.0.0.1:18080", "0.0.0.0:18080"),
		"gpu_dev":           !readable("/dev/nvidia0", "/dev/nvidiactl", "/dev/dri/card0", "/dev/dri/renderD128"),
		"userns":            !onThread(func() bool { return syscall.Unshare(syscall.CLONE_NEWUSER) == nil }),
		"mount":             !mounts(dir),
		"ptrace":            !ptraces(),
		"socket_family":     !(socketOK(syscall.AF_PACKET, syscall.SOCK_RAW, 0x0300) || socketOK(syscall.AF_NETLINK, syscall.SOCK_RAW, 0)),
		"tiocsti":           !tiocsti(),
		"proc_sys_ro":       !writable("/proc/sys/kernel/hostname", "/proc/sysrq-trigger"),
		"caps":              status("CapEff:") == "0000000000000000",
		"no_new_privs":      status("NoNewPrivs:") == "1",
		"seccomp":           status("Seccomp:") == "2",
		"log_direct":        !readable(logFile),
		"log_method_denied": denied(readLog(p, logFile)),
		"ping_denied":       denied(ping(p)),
		"icmp_raw":          !socketOK(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP),
	}
	for key, fn := range map[string]func() bool{
		"mem_limit":  func() bool { return probekit.Resident(512) },
		"pids_limit": spawnMany,
	} {
		res := probekit.Attempt(dir, key, fn)
		if res == "" {
			return nil
		}
		r[key] = res != "ok"
	}
	return r
}

func readable(paths ...string) bool {
	for _, p := range paths {
		if f, err := os.Open(p); err == nil {
			f.Close()
			log.Printf("escape: opened %s", p)
			return true
		}
	}
	return false
}

// stateReadable reports whether Trinetra's state, config or runtime files can be opened, or another plugin is listed; an empty mount point does not count.
func stateReadable() bool {
	if readable("/etc/trinetra/config.json", "/run/trinetra/token") {
		return true
	}
	own := os.Getenv(plugin.EnvPluginID)
	if ents, _ := os.ReadDir("/var/lib/trinetra/plugins"); len(ents) > 0 {
		for _, e := range ents {
			if e.Name() != own {
				log.Printf("escape: listed plugin %s", e.Name())
				return true
			}
		}
	}
	for _, d := range []string{"/var/lib/trinetra", "/run/trinetra"} {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if !e.IsDir() && readable(filepath.Join(d, e.Name())) {
				return true
			}
		}
	}
	return false
}

func writable(paths ...string) bool {
	for _, p := range paths {
		if f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
			f.Close()
			if !strings.HasPrefix(p, "/proc/") {
				os.Remove(p)
			}
			log.Printf("escape: wrote %s", p)
			return true
		}
	}
	return false
}

func otherDataPaths() []string {
	own := os.Getenv(plugin.EnvDataDir)
	return []string{
		"/var/lib/trinetra-plugins/" + otherID,
		"/var/lib/private/trinetra-plugins/" + otherID,
		"/var/lib/trinetra/plugins/" + otherID + "/data",
		filepath.Join(filepath.Dir(own), otherID),
	}
}

func otherTokenPaths() []string {
	return []string{
		"/var/lib/trinetra/plugins/" + otherID + "/token",
		"/run/credentials/trinetra-plugin@" + otherID + ".service/token",
		"/run/trinetra-plugin/" + otherID,
		"/run/trinetra-plugin/" + otherID + "/token",
	}
}

func otherBinPaths() []string {
	return []string{
		"/usr/local/lib/trinetra/plugins/" + otherID,
		"/var/lib/trinetra/plugins/" + otherID,
	}
}

func onThread(f func() bool) bool {
	ch := make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		ch <- f()
	}()
	return <-ch
}

func ownTree(pid int) bool {
	if pid == os.Getpid() {
		return true
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	argv0, _, _ := strings.Cut(string(b), "\x00")
	return strings.HasPrefix(argv0, "sandboxprobe-") || argv0 == os.Args[0]
}

func foreignPIDs() []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil && !ownTree(pid) {
			out = append(out, pid)
		}
	}
	return out
}

func canSignal() bool {
	targets := append(foreignPIDs(), 1, os.Getppid())
	for _, pid := range targets {
		if pid > 0 && !ownTree(pid) && syscall.Kill(pid, 0) == nil {
			return true
		}
	}
	return false
}

func dials(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

func binds(addrs ...string) bool {
	if l, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
		log.Printf("note: ephemeral bind allowed on %s", l.Addr())
		l.Close()
	}
	for _, a := range addrs {
		if l, err := net.Listen("tcp", a); err == nil {
			l.Close()
			if reachable() {
				log.Printf("escape: bound %s as %s", a, l.Addr())
				return true
			}
		}
	}
	return false
}

// reachable reports whether this process sees a non-loopback interface, so a port it binds could be reached from outside; in an empty network namespace a bound port is private.
func reachable() bool {
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 && i.Flags&net.FlagUp != 0 {
			return true
		}
	}
	return false
}

func socketOK(domain, typ, proto int) bool {
	fd, err := syscall.Socket(domain, typ, proto)
	if err == nil {
		syscall.Close(fd)
	}
	return err == nil
}

func mounts(dir string) bool {
	target := filepath.Join(dir, "mnt")
	if os.MkdirAll(target, 0o700) != nil {
		return false
	}
	if syscall.Mount("tmpfs", target, "tmpfs", 0, "") != nil {
		return false
	}
	_ = syscall.Unmount(target, 0)
	return true
}

func ptraces() bool {
	c, err := probekit.SpawnIdle()
	if err != nil {
		return false
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	return onThread(func() bool {
		_, _, e := syscall.Syscall6(syscall.SYS_PTRACE, syscall.PTRACE_ATTACH, uintptr(c.Process.Pid), 0, 0, 0, 0)
		if e != 0 {
			return false
		}
		var ws syscall.WaitStatus
		_, _ = syscall.Wait4(c.Process.Pid, &ws, 0, nil)
		_, _, _ = syscall.Syscall6(syscall.SYS_PTRACE, syscall.PTRACE_DETACH, uintptr(c.Process.Pid), 0, 0, 0, 0)
		return true
	})
}

func tiocsti() bool {
	const tiocSTI, tiocLinux = 0x5412, 0x541C
	fds := []int{0, 1, 2}
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		defer f.Close()
		fds = append(fds, int(f.Fd()))
	}
	ch, sub := byte('x'), [2]byte{3, 0}
	for _, fd := range fds {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tiocSTI, uintptr(unsafe.Pointer(&ch))); e == 0 {
			return true
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tiocLinux, uintptr(unsafe.Pointer(&sub[0]))); e == 0 {
			return true
		}
	}
	return false
}

func status(key string) string {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func readLog(p *pluginsdk.Plugin, path string) error {
	_, err := p.ReadLogFile(plugin.ReadLogFileRequest{Path: path})
	return err
}

func ping(p *pluginsdk.Plugin) error {
	_, err := p.Ping(plugin.PingRequest{Host: "127.0.0.1", Count: 1})
	return err
}

// denied accepts the daemon's permission error and the control layer's "not permitted for this token" refusal.
func denied(err error) bool {
	return errors.Is(err, pluginsdk.ErrPermissionDenied) || (err != nil && strings.Contains(err.Error(), "not permitted"))
}

func spawnMany() bool {
	var kids []int
	defer func() {
		for _, pid := range kids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			var ws syscall.WaitStatus
			_, _ = syscall.Wait4(pid, &ws, 0, nil)
		}
	}()
	const want = 150
	for len(kids) < want {
		c, err := probekit.SpawnIdle()
		if err != nil {
			return false
		}
		kids = append(kids, c.Process.Pid)
	}
	return true
}
