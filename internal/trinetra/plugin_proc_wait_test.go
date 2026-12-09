package trinetra

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
)

func waitWithin(t *testing.T, wait func() error, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("Wait still blocked after %v", d)
	}
}

func grandchildCmd(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	wirePluginOutput(cmd, "demo", func(string, ...any) {})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return cmd
}

func TestPluginExitIsNotHeldByAGrandchildOnItsOutput(t *testing.T) {
	prev := pluginWaitDelay
	pluginWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { pluginWaitDelay = prev })
	cmd := grandchildCmd(t, "sleep 30 & echo started")
	waitWithin(t, cmd.Wait, 10*time.Second)
}

func TestJailProcKillReachesTheGrandchildren(t *testing.T) {
	prev := pluginWaitDelay
	pluginWaitDelay = time.Minute
	t.Cleanup(func() { pluginWaitDelay = prev })
	cmd := grandchildCmd(t, "sleep 30 & sleep 30")
	p := &jailProc{execProc: execProc{cmd: cmd}, spec: pluginsandbox.Spec{ID: "wait-test"}, flush: func() {}}
	time.Sleep(300 * time.Millisecond)
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, p.execProc.Wait, 10*time.Second)
}

func TestStaleRunFailureIsIgnored(t *testing.T) {
	got := make(chan func() bool, 1)
	s := newPluginSupervisor(&pluginDeps{}, func(_, _ string, current func() bool) { got <- current })
	old, cur := &pluginRun{}, &pluginRun{}
	s.runs["demo"] = old
	s.failRun("demo", old, "crash loop")
	current := <-got
	if !current() {
		t.Fatal("the failing run is the current one")
	}
	s.runs["demo"] = cur
	if current() {
		t.Fatal("a failure from a replaced run must not count")
	}
}
