//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
)

func runPluginExec(mode execMode) int {
	enter := pluginsandbox.Enter
	switch mode {
	case execProbe:
		enter = pluginsandbox.EnterProbe
	case execUnisolated:
		enter = pluginsandbox.EnterUnisolated
	}
	if err := enter(); err != nil {
		fmt.Fprintf(stderr, "trinetra plugin-exec: %v\n", err)
		return 1
	}
	return 0
}

const unisolatedNoNewPrivs = true

// makeNotDumpable stops processes of the daemon's own user, such as unisolated plugins, from ptracing the daemon.
func makeNotDumpable() error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, 4, 0, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_DUMPABLE: %w", e)
	}
	return nil
}

// execNoNewPrivs sets no_new_privs, so setuid programs such as sudo cannot raise the plugin's privileges, and execs bin.
func execNoNewPrivs(bin string) error {
	runtime.LockOSThread()
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, 38, 1, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e)
	}
	return syscall.Exec(bin, []string{bin}, os.Environ())
}

// unisolatedUserCommand starts an unisolated plugin under the daemon's own user through plugin-exec --nnp.
func unisolatedUserCommand(bin string) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(self, "plugin-exec", "--nnp", bin), nil
}
