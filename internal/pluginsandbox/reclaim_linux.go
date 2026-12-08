//go:build linux

package pluginsandbox

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	sysPidfdOpen       = 434
	sysPidfdSendSignal = 424
)

var (
	killAttempts = 50
	killInterval = 100 * time.Millisecond

	// killProcess sends SIGKILL to pid after verify confirms it is still the intended process; it uses a pidfd where available so a reused pid is never hit.
	killProcess = func(pid int, verify func() bool) error {
		fd, _, e := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
		if e == 0 {
			defer syscall.Close(int(fd))
			if !verify() {
				return nil
			}
			if _, _, e := syscall.Syscall6(sysPidfdSendSignal, fd, uintptr(syscall.SIGKILL), 0, 0, 0, 0); e != 0 && e != syscall.ESRCH {
				return e
			}
			return nil
		}
		if !verify() {
			return nil
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			return err
		}
		return nil
	}
)

func procExe(procRoot string, pid int) string {
	exe, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(exe, " (deleted)")
}

func legacyMatch(procRoot string, pid, uid int, exeRoot string) bool {
	if u, ok := procRealID(procRoot, pid, "Uid"); !ok || u != uid {
		return false
	}
	return strings.HasPrefix(procExe(procRoot, pid), strings.TrimSuffix(exeRoot, "/")+"/")
}

// killLegacyProcesses SIGKILLs the old shared user's processes that run from exeRoot and waits until none remain.
func killLegacyProcesses(procRoot string, uid int, exeRoot string) error {
	if uid <= 0 || exeRoot == "" {
		return nil
	}
	var left []int
	for i := 0; i < killAttempts; i++ {
		left = left[:0]
		for _, pid := range procPIDs(procRoot) {
			if legacyMatch(procRoot, pid, uid, exeRoot) {
				left = append(left, pid)
				pid := pid
				if err := killProcess(pid, func() bool { return legacyMatch(procRoot, pid, uid, exeRoot) }); err != nil {
					return err
				}
			}
		}
		if len(left) == 0 {
			return nil
		}
		time.Sleep(killInterval)
	}
	return fmt.Errorf("legacy plugin processes %v survived SIGKILL", left)
}

func cgroupPIDs(dir string) []int {
	b, _ := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	var out []int
	for _, f := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(f); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// killCgroup kills everything in the cgroup (cgroup.kill, else SIGKILL per pid) and waits for it to empty.
func killCgroup(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	viaFile := os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0o644) == nil
	id := filepath.Base(dir)
	for i := 0; i < killAttempts; i++ {
		pids := cgroupPIDs(dir)
		if len(pids) == 0 {
			return nil
		}
		if !viaFile {
			for _, pid := range pids {
				pid := pid
				_ = killProcess(pid, func() bool { return inPluginCgroup(pid, id) })
			}
		}
		time.Sleep(killInterval)
	}
	return fmt.Errorf("processes remain in %s after SIGKILL", dir)
}

// procMount is where /proc is mounted; tests point it at a fake tree.
var procMount = "/proc"

// inPluginCgroup reports whether pid is still in the plugin's cgroup, so a pid that moved or was reused is never signalled.
func inPluginCgroup(pid int, id string) bool {
	b, err := os.ReadFile(filepath.Join(procMount, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return false
	}
	suffix := "trinetra-plugins/" + id
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.HasSuffix(l, "/"+suffix) || strings.HasSuffix(l, ":"+suffix) {
			return true
		}
	}
	return false
}

func removeCgroup(dir string) error {
	var err error
	for i := 0; i < 20; i++ {
		if err = os.Remove(dir); err == nil || os.IsNotExist(err) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

func pidFilePath(s Spec) string {
	if !filepath.IsAbs(s.RootDir) {
		return ""
	}
	return filepath.Join(filepath.Dir(s.RootDir), ".pid-"+s.ID)
}

// procStartTime returns field 22 of /proc/<pid>/stat, the process start time in clock ticks since boot.
func procStartTime(pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join(procMount, strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(string(b)[i+1:])
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}

// writePidFile records the plugin's pid and start time so a later reclaim can tell it from a reused pid.
func writePidFile(s Spec, pid int) {
	st, ok := procStartTime(pid)
	if !ok {
		return
	}
	path := pidFilePath(s)
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(strconv.Itoa(pid) + " " + st + "\n")
	_ = f.Close()
}

// killStalePid kills the previous instance recorded in the pidfile when its pid and start time still match.
func killStalePid(s Spec) error {
	path := pidFilePath(s)
	if path == "" {
		return nil
	}
	defer os.Remove(path)
	pf, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(pf, 256))
	pf.Close()
	if err != nil {
		return nil
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return nil
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil || pid <= 1 {
		return nil
	}
	same := func() bool {
		st, ok := procStartTime(pid)
		return ok && st == f[1]
	}
	if !same() {
		return nil
	}
	if err := killProcess(pid, same); err != nil {
		return err
	}
	for i := 0; i < killAttempts; i++ {
		if !same() {
			return nil
		}
		time.Sleep(killInterval)
	}
	return fmt.Errorf("previous instance %d of plugin %s survived SIGKILL", pid, s.ID)
}

// reclaimStale ends any previous instance of the plugin before a new launch.
func reclaimStale(s Spec) error {
	dir := filepath.Join(cgroupRoot, "trinetra-plugins", s.ID)
	if err := killCgroup(dir); err != nil {
		return err
	}
	if err := removeCgroup(dir); err != nil {
		return err
	}
	return killStalePid(s)
}
