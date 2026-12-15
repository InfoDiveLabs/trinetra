//go:build linux

package trinetra

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

func sleepersWith(arg string) []string {
	var pids []string
	ents, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range ents {
		b, err := os.ReadFile(p)
		if err == nil && bytes.Equal(b, []byte("sleep\x00"+arg+"\x00")) {
			pids = append(pids, filepath.Base(filepath.Dir(p)))
		}
	}
	return pids
}

// TestSudoTimeoutEndsCommand runs the real sudo, as a non-root user with passwordless sudo (GitHub's runner user).
func TestSudoTimeoutEndsCommand(t *testing.T) {
	if os.Getenv("TRINETRA_SUDO_TEST") != "1" || os.Geteuid() == 0 {
		t.Skip("set TRINETRA_SUDO_TEST=1 and run as a non-root user with passwordless sudo")
	}
	if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
		t.Fatalf("passwordless sudo: %v %s", err, out)
	}
	shortKill(t, 2*time.Second, 3*time.Second)
	const deadline = time.Second
	run := func(args ...string) (pluginhost.ExecRecord, time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		ctx, tr := pluginhost.WithExecTrace(ctx)
		start := time.Now()
		_, err := (cancelExec{ctx}).Run("sudo", append([]string{"-n"}, args...)...)
		return tr.Last(), time.Since(start), err
	}

	relayed := fmt.Sprintf("61.%d", os.Getpid()%1000)
	rec, el, err := run("sleep", relayed)
	t.Logf("relayed: %v after %v: %+v", err, el, rec)
	if err == nil || el > deadline+killGrace+time.Second {
		t.Fatalf("sudo sleep ran %v past a %v deadline: %v", el, deadline, err)
	}
	if len(rec.Kills) == 0 || rec.Kills[0].Signal != "SIGTERM" || rec.Kills[0].Errno != "" {
		t.Fatalf("SIGTERM to sudo's pid must be allowed: %+v", rec.Kills)
	}
	time.Sleep(300 * time.Millisecond)
	if p := sleepersWith(relayed); len(p) != 0 {
		t.Fatalf("sleep %s survived: pids %v", relayed, p)
	}

	ignored := fmt.Sprintf("62.%d", os.Getpid()%1000)
	t.Cleanup(func() { _ = exec.Command("sudo", "-n", "pkill", "-KILL", "-xf", "sleep "+ignored).Run() })
	rec, el, err = run("sh", "-c", `trap "" TERM; exec sleep `+ignored)
	t.Logf("ignored: %v after %v: %+v", err, el, rec)
	if err == nil || el > deadline+killGrace+time.Second+lingerMax+time.Second {
		t.Fatalf("blocked %v", el)
	}
	if !rec.StillRunning || rec.LingerMS < lingerMax.Milliseconds() {
		t.Fatalf("an orphaned root command must be seen in sudo's process group and reported: %+v", rec)
	}
	if p := sleepersWith(ignored); len(p) != 1 {
		t.Fatalf("expected the orphan to be visible: %v", p)
	}
}
