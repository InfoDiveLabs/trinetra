package trinetra

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

var (
	killGrace  = 5 * time.Second
	lingerMax  = 30 * time.Second
	lingerPoll = 100 * time.Millisecond
	groupAlive = func(pgid int) bool {
		err := syscall.Kill(-pgid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}
)

const traceTail = 2 << 10

// killLog sends a cancelled command SIGTERM, then SIGKILL after killGrace, to its pid and its process group, and records each attempt.
type killLog struct {
	mu       sync.Mutex
	start    time.Time
	attempts []pluginhost.KillAttempt
	timer    *time.Timer
	stopped  bool
}

// killableCmd starts name in a new session, so sudo never takes a pty and its command stays in the session's process group.
func killableCmd(ctx context.Context, name string, args ...string) (*exec.Cmd, *killLog) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	k := &killLog{start: time.Now()}
	cmd.Cancel = func() error {
		p := cmd.Process
		k.signal(p, syscall.SIGTERM)
		k.mu.Lock()
		if !k.stopped {
			k.timer = time.AfterFunc(killGrace, func() {
				defer safego.Catch("exec:kill", nil)
				k.signal(p, syscall.SIGKILL)
			})
		}
		k.mu.Unlock()
		return nil
	}
	cmd.WaitDelay = killGrace + time.Second
	return cmd, k
}

func (k *killLog) signal(p *os.Process, sig syscall.Signal) {
	k.add(sig, fmt.Sprintf("pid %d", p.Pid), p.Signal(sig))
	if sig == syscall.SIGKILL && !groupAlive(p.Pid) {
		return
	}
	k.add(sig, fmt.Sprintf("group %d", p.Pid), syscall.Kill(-p.Pid, sig))
}

func (k *killLog) add(sig syscall.Signal, to string, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return
	}
	k.attempts = append(k.attempts, pluginhost.KillAttempt{AtMS: time.Since(k.start).Milliseconds(), Signal: signalName(sig), To: to, Errno: errnoName(err)})
}

func (k *killLog) stop() []pluginhost.KillAttempt {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stopped = true
	if k.timer != nil {
		k.timer.Stop()
	}
	return k.attempts
}

// finish stops the pending SIGKILL once cmd has returned and its process group is gone, so it never reaches a recycled group.
func (k *killLog) finish(pid int) {
	if !groupAlive(pid) {
		k.stop()
	}
}

// runCombinedTimeout runs name under a deadline of d and returns its stdout and stderr together.
func runCombinedTimeout(d time.Duration, name string, args ...string) ([]byte, *killLog, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd, k := killableCmd(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		k.finish(cmd.Process.Pid)
	} else {
		k.stop()
	}
	return out, k, err
}

// runKillable runs cmd; when ctx ended it, it then waits up to lingerMax for the process group to be gone, so a busy target stays busy while anything of the command still runs.
func runKillable(ctx context.Context, cmd *exec.Cmd, k *killLog) (pluginhost.ExecRecord, error) {
	err := cmd.Run()
	rec := pluginhost.ExecRecord{Argv: cmd.Args}
	if cmd.Process != nil && ctx.Err() != nil {
		ls := time.Now()
		for groupAlive(cmd.Process.Pid) {
			if time.Since(ls) >= lingerMax {
				rec.StillRunning = true
				break
			}
			time.Sleep(lingerPoll)
		}
		rec.LingerMS = time.Since(ls).Milliseconds()
	}
	rec.Kills = k.stop()
	rec.ElapsedMS = time.Since(k.start).Milliseconds()
	if ps := cmd.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			rec.Signal = signalName(ws.Signal())
		} else {
			code := ps.ExitCode()
			rec.ExitCode = &code
		}
	}
	return rec, err
}

func signalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGHUP:
		return "SIGHUP"
	}
	return s.String()
}

func errnoName(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, syscall.EPERM):
		return "EPERM"
	case errors.Is(err, syscall.ESRCH):
		return "ESRCH"
	case errors.Is(err, os.ErrProcessDone):
		return "done"
	}
	return err.Error()
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	b   []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	if t.b = append(t.b, p...); len(t.b) > 2*t.max {
		t.b = append(t.b[:0], t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailWriter) String() string { return string(t.b[max(0, len(t.b)-t.max):]) }
