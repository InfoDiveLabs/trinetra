//go:build linux

package trinetra

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProbeRunEnvironment(t *testing.T) {
	out, exit, err := runHostProbe(context.Background(), []string{"env"}, 4096)
	if err != nil || exit != 0 {
		t.Fatalf("%v %d", err, exit)
	}
	s := string(out)
	if !strings.Contains(s, "LC_ALL=C\n") || !strings.Contains(s, "PATH="+probePath+"\n") || strings.Count(s, "\n") != 2 {
		t.Fatalf("env: %q", s)
	}
}

func waitGone(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		if st, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); bytes.Contains(st, []byte(") Z ")) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("grandchild %d still alive", pid)
}

func TestProbeRunKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, _, err := runHostProbe(ctx, []string{"sh", "-c", "sleep 30 & echo $! > " + pidFile + "; sleep 30"}, 64)
	if err == nil {
		t.Fatal("want timeout")
	}
	waitGone(t, pidFile)
}

func TestProbeRunReapsGroupOnNormalExit(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	_, _, err := runHostProbe(context.Background(), []string{"sh", "-c", "sleep 30 >/dev/null 2>&1 & echo $! > " + pidFile}, 64)
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, pidFile)
}

func TestProbeRunCapsOutputAndExit(t *testing.T) {
	out, exit, err := runHostProbe(context.Background(), []string{"sh", "-c", "yes | head -c 100000; exit 4"}, 100)
	if err != nil || exit != 4 || len(out) != 100 {
		t.Fatalf("%d %d %v", len(out), exit, err)
	}
	if _, _, err := runHostProbe(context.Background(), []string{"no-such-binary-x"}, 10); err == nil {
		t.Fatal("want error")
	}
}

func TestReadHostProbeFile(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "f")
	os.WriteFile(f, []byte("abcdef"), 0o644)
	if b, err := readHostProbeFile(context.Background(), f, 3); err != nil || string(b) != "abc" {
		t.Fatalf("%q %v", b, err)
	}
	ln := filepath.Join(d, "ln")
	os.Symlink(f, ln)
	if _, err := readHostProbeFile(context.Background(), ln, 3); err == nil {
		t.Fatal("followed symlink")
	}
	if _, err := readHostProbeFile(context.Background(), d, 3); err == nil {
		t.Fatal("read a directory")
	}
	fifo := filepath.Join(d, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostProbeFile(context.Background(), fifo, 3); err == nil {
		t.Fatal("read a fifo")
	}
}
