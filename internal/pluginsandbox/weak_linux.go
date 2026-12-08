//go:build linux

package pluginsandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const unisolatedTokenName = "token"

// EnterUnisolated runs in the re-exec'd launcher child for a plugin without namespaces: it stages the token, applies rlimits and no_new_privs, drops to the spec's identity and execs the plugin; it returns only on error.
func EnterUnisolated() error {
	runtime.LockOSThread()
	if os.Geteuid() != 0 {
		return fmt.Errorf("must run as root to drop privileges")
	}
	s, err := decodeSpec()
	if err != nil {
		return err
	}
	_ = os.Unsetenv(SpecEnv)
	if s.UID == 0 || s.GID == 0 || s.SupGID == 0 {
		return fmt.Errorf("refusing to run a plugin as root (uid %d, gid %d, supplementary gid %d)", s.UID, s.GID, s.SupGID)
	}
	tok, err := os.ReadFile(s.TokenPath)
	if err != nil {
		return err
	}
	if err := writeRunToken(s, tok); err != nil {
		return err
	}
	rls, err := pluginrt.Rlimits(s.Limits)
	if err != nil {
		return err
	}
	for _, r := range rls {
		if r.Resource == syscall.RLIMIT_DATA && s.CgroupApplied {
			continue
		}
		if err := syscall.Setrlimit(r.Resource, &syscall.Rlimit{Cur: r.Cur, Max: r.Max}); err != nil {
			return fmt.Errorf("setrlimit %d: %w", r.Resource, err)
		}
	}
	if err := dropBoundingSet(); err != nil {
		return err
	}
	if err := syscall.Setgroups([]int{s.SupGID}); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(s.GID); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(s.UID); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	if err := dropAllCapabilities(); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e)
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetPdeathsig, uintptr(syscall.SIGKILL), 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("PR_SET_PDEATHSIG: %w", e)
	}
	if err := parentAlive(); err != nil {
		return err
	}
	if err := closeInheritedFDs(); err != nil {
		return err
	}
	return syscall.Exec(s.BinPath, []string{s.BinPath}, s.Env)
}

// writeRunToken stages the token in the plugin's run dir without following a link the plugin may have planted there.
func writeRunToken(s Spec, tok []byte) error {
	path := filepath.Join(s.RunDir, unisolatedTokenName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o400)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if _, err := f.Write(tok); err != nil {
		return err
	}
	return f.Chown(s.UID, s.GID)
}
