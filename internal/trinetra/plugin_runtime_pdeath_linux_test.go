//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

const pluginPdeathHelperEnv = "TRINETRA_TEST_PLUGIN_PDEATH_HELPER"

func TestPluginPdeathHelperProcess(t *testing.T) {
	if os.Getenv(pluginPdeathHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	runtime.LockOSThread()
	pluginIsRoot = func() bool { return false }
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	tokenPath := filepath.Join(os.Getenv(pluginPdeathHelperEnv+"_DIR"), "token")
	proc, err := startExecProc(plugin.Installed{ID: "demo"}, os.Getenv(pluginPdeathHelperEnv+"_BIN"), "/nonexistent/host.sock", tokenPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv(pluginPdeathHelperEnv+"_PID"), []byte(strconv.Itoa(proc.(*execProc).cmd.Process.Pid)), 0o644)
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

func waitProcGone(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if procGone(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("%s %d still alive after its parent died", what, pid)
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	out, _ := os.ReadFile(path)
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("helper did not write a pid: %q (%v)", out, err)
	}
	return pid
}

func TestStartExecProc_PluginDiesWhenDaemonIsKilled(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "plugin.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "pid")
	cmd := exec.Command(os.Args[0], "-test.run=^TestPluginPdeathHelperProcess$")
	cmd.Env = append(os.Environ(), pluginPdeathHelperEnv+"=1", pluginPdeathHelperEnv+"_BIN="+script,
		pluginPdeathHelperEnv+"_PID="+pidFile, pluginPdeathHelperEnv+"_DIR="+dir)
	_ = cmd.Run()
	waitProcGone(t, readPid(t, pidFile), "plugin")
}

const armHelperEnv = "TRINETRA_TEST_ARM_HELPER"

func TestArmPluginParentDeathHelperProcess(t *testing.T) {
	if os.Getenv(armHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	runtime.LockOSThread()
	if err := armPluginParentDeath(os.Getppid()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv(armHelperEnv+"_PID"), []byte(strconv.Itoa(os.Getpid())), 0o644)
	_ = syscall.Exec("/bin/sleep", []string{"sleep", "60"}, os.Environ())
	os.Exit(3)
}

func TestArmPluginParentDeath_SurvivesExecAndFiresOnParentDeath(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	mid := exec.Command("/bin/sh", "-c", os.Args[0]+" -test.run=^TestArmPluginParentDeathHelperProcess$ & sleep 2; kill -9 $$")
	mid.Env = append(os.Environ(), armHelperEnv+"=1", armHelperEnv+"_PID="+pidFile)
	_ = mid.Run()
	waitProcGone(t, readPid(t, pidFile), "armed process")
}

func TestArmPluginParentDeath_RejectsReparentedProcess(t *testing.T) {
	if err := armPluginParentDeath(os.Getppid() + 1); err == nil {
		t.Fatal("expected an error when the parent is not the expected pid")
	}
}
