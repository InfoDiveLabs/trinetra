//go:build linux

package trinetra

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
