package plugincheck

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

const maxCaptured = 1 << 20

type runFunc func(ctx context.Context, name string, args, env []string, dir string) (stdout, stderr []byte, err error)

// tailBuffer keeps the last maxCaptured bytes written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= maxCaptured {
		p = p[len(p)-maxCaptured:]
		t.b = append(t.b[:0], p...)
		return n, nil
	}
	t.b = append(t.b, p...)
	if len(t.b) > 2*maxCaptured {
		t.b = append(t.b[:0], t.b[len(t.b)-maxCaptured:]...)
	}
	return n, nil
}

func (t *tailBuffer) Bytes() []byte {
	if len(t.b) > maxCaptured {
		return bytes.Clone(t.b[len(t.b)-maxCaptured:])
	}
	return t.b
}

// run is the only place the check starts a process.
var run runFunc = func(ctx context.Context, name string, args, env []string, dir string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env == nil {
		env = []string{}
	}
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	killGroup(cmd)
	var so, se tailBuffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	return so.Bytes(), se.Bytes(), err
}
