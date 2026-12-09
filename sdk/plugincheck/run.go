package plugincheck

import (
	"bytes"
	"context"
	"os/exec"
)

type runFunc func(ctx context.Context, name string, args, env []string, dir string) (stdout, stderr []byte, err error)

// run is the only place the check starts a process.
var run runFunc = func(ctx context.Context, name string, args, env []string, dir string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env == nil {
		env = []string{}
	}
	cmd.Env = env
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	return so.Bytes(), se.Bytes(), err
}
