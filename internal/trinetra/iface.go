package trinetra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Exec interface {
	Run(name string, args ...string) ([]byte, error)
}

type osExec struct{}

// execTimeout bounds each external command.
var execTimeout = 60 * time.Second

func (osExec) Run(name string, args ...string) ([]byte, error) {
	// Bound external commands: a hung df/docker/systemctl/smartctl would
	// otherwise block the caller forever.
	return runWithTimeout(execTimeout, name, args...)
}

// runWithTimeout runs name with args under a hard deadline, killing the whole process group
// on expiry -- otherwise a grandchild.
func runWithTimeout(d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return timedCmd(ctx, name, args...).CombinedOutput()
}

// runStdout is runWithTimeout returning stdout only, with up to 512 bytes of stderr in the error.
func runStdout(d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return runStdoutCtx(ctx, name, args...)
}

// runStdoutCtx is runStdout bounded by ctx, which also stops the command when cancelled; ctx's exec trace gets the run.
func runStdoutCtx(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd, k := killableCmd(ctx, name, args...)
	var stdout bytes.Buffer
	stderr := &headTail{head: 512, tail: tailWriter{max: traceTail}}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	rec, err := runKillable(ctx, cmd, k)
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(stderr.h) > 0 {
		err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.h))
	}
	rec.Stdout, rec.Stderr = string(stdout.Bytes()[max(0, stdout.Len()-traceTail):]), stderr.tail.String()
	pluginhost.ExecTraceOf(ctx).Set(rec)
	return stdout.Bytes(), err
}

// headTail keeps the first head bytes and the last tail.max bytes written to it.
type headTail struct {
	head int
	h    []byte
	tail tailWriter
}

func (w *headTail) Write(p []byte) (int, error) {
	if room := w.head - len(w.h); room > 0 {
		w.h = append(w.h, p[:min(room, len(p))]...)
	}
	return w.tail.Write(p)
}

type FileSource interface {
	Read(path string) ([]byte, error)
	Glob(pattern string) ([]string, error)
}

type osFS struct{}

func (osFS) Read(path string) ([]byte, error)      { return os.ReadFile(path) }
func (osFS) Glob(pattern string) ([]string, error) { return filepath.Glob(pattern) }
