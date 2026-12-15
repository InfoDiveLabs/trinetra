//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestUnisolatedPluginHasNoNewPrivs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root daemon runs unisolated plugins through the dropping launcher")
	}
	prevRoot, prevPrep := pluginIsRoot, pluginPrepareRuntimeDir
	pluginIsRoot = func() bool { return false }
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	t.Cleanup(func() { pluginIsRoot, pluginPrepareRuntimeDir = prevRoot, prevPrep })

	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	script := filepath.Join(dir, "plugin.sh")
	body := "#!/bin/sh\ngrep NoNewPrivs /proc/self/status > " + out + "\nif sudo -n true 2>/dev/null; then echo sudo=ok >> " + out + "; else echo sudo=refused >> " + out + "; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	proc, err := startProc(plugin.Installed{ID: "demo"}, script, "/nonexistent/host.sock", filepath.Join(dir, "token"), procUnisolated)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.(*execProc).cmd.Wait()
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "NoNewPrivs:\t1") {
		t.Fatalf("plugin runs without no_new_privs: %q", b)
	}
	if exec.Command("sudo", "-n", "true").Run() == nil && !strings.Contains(string(b), "sudo=refused") {
		t.Fatalf("sudo works for the test user but was not refused to the plugin: %q", b)
	}
}

const dumpableHelperEnv = "TRINETRA_TEST_DUMPABLE_HELPER"

func TestDumpableHelperProcess(t *testing.T) {
	if os.Getenv(dumpableHelperEnv) != "1" {
		t.Skip("helper process only")
	}
	pluginIsRoot = func() bool { return false }
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	pluginAudit = func(plugin.AuditEntry) error { return nil }
	dir := os.Getenv(dumpableHelperEnv + "_DIR")
	before, _, _ := syscall.RawSyscall(syscall.SYS_PRCTL, 3, 0, 0)
	proc, err := startUnisolated(plugin.Installed{ID: "demo"}, "/bin/true", "/nonexistent/host.sock", filepath.Join(dir, "token"))
	if err != nil {
		fmt.Println("start:", err)
		os.Exit(2)
	}
	_ = proc.(*execProc).cmd.Wait()
	after, _, _ := syscall.RawSyscall(syscall.SYS_PRCTL, 3, 0, 0)
	_, reason := detectOwn(osFS{}, pathExists)
	fmt.Printf("before=%d after=%d own=%s\n", before, after, reason)
	os.Exit(0)
}

func TestUnisolatedStartMakesTheDaemonNotDumpable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root daemon drops unisolated plugins to another user")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDumpableHelperProcess$")
	cmd.Env = append(os.Environ(), dumpableHelperEnv+"=1", dumpableHelperEnv+"_DIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(string(out), "before=1 after=0") {
		t.Fatalf("daemon still dumpable after an unisolated start: %s", out)
	}
	if strings.Contains(string(out), "own=could not tell") {
		t.Fatalf("own-container detection broke once not dumpable: %s", out)
	}
}
