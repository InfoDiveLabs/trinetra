//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const pdeathHelperEnv = "TRINETRA_TEST_PDEATH_HELPER"

// TestPdeathHelperProcess is the re-exec'd parent: it spawns a long-lived child through
// startWebProc, writes the child pid to a file, then SIGKILLs itself.
func TestPdeathHelperProcess(t *testing.T) {
	if os.Getenv(pdeathHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	proc, err := startWebProc(os.Getenv(pdeathHelperEnv+"_BIN"), []string{"PATH=/bin:/usr/bin"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv(pdeathHelperEnv+"_PID"), []byte(strconv.Itoa(proc.(*execProc).cmd.Process.Pid)), 0o644)
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

func TestStartWebProc_ChildDiesWhenParentIsKilled(t *testing.T) {
	script := filepath.Join(t.TempDir(), "child.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command(os.Args[0], "-test.run=^TestPdeathHelperProcess$")
	cmd.Env = append(os.Environ(), pdeathHelperEnv+"=1", pdeathHelperEnv+"_BIN="+script, pdeathHelperEnv+"_PID="+pidFile)
	_ = cmd.Run()
	out, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("helper did not print a pid: %q (%v)", out, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if procGone(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child %d still alive after its parent was SIGKILLed", pid)
}

// procGone reports whether pid no longer exists or is an unreaped zombie.
func procGone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	s := string(b)
	return s[strings.LastIndexByte(s, ')')+2] == 'Z'
}
