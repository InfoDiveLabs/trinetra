//go:build !linux

package trinetra

import (
	"errors"
	"fmt"
	"os/exec"
)

func runPluginExec(execMode) int {
	fmt.Fprintln(stderr, "trinetra plugin-exec: the sandboxed launcher is only available on linux")
	return 1
}

const unisolatedNoNewPrivs = false

func makeNotDumpable() error { return nil }

func execNoNewPrivs(string) error { return errors.New("no_new_privs is only available on linux") }

func unisolatedUserCommand(bin string) (*exec.Cmd, error) { return exec.Command(bin), nil }
