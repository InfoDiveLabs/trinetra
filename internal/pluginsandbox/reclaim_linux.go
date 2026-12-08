//go:build linux

package pluginsandbox

import (
	"fmt"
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
	for i := 0; i < killAttempts; i++ {
		pids := cgroupPIDs(dir)
		if len(pids) == 0 {
			return nil
		}
		if !viaFile {
			for _, pid := range pids {
				_ = killProcess(pid, func() bool { return true })
			}
		}
		time.Sleep(killInterval)
	}
	return fmt.Errorf("processes remain in %s after SIGKILL", dir)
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
	return filepath.Join(filepath.Dir(s.RootDir), ".pid-"+s.ID)
}

func writePidFile(s Spec, pid int) {
	_ = os.WriteFile(pidFilePath(s), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// killStalePid kills the previous instance recorded in the pidfile when /proc/<pid>/exe is still the plugin binary.
func killStalePid(s Spec) error {
	b, err := os.ReadFile(pidFilePath(s))
	if err != nil {
		return nil
	}
	defer os.Remove(pidFilePath(s))
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return nil
	}
	want, err := os.Stat(s.BinPath)
	if err != nil {
		return nil
	}
	same := func() bool {
		got, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
		return err == nil && os.SameFile(want, got)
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
