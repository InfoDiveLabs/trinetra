//go:build !linux

package pluginsandbox

import (
	"errors"
	"os/exec"
)

var errUnsupported = errors.New("pluginsandbox: namespace jails are only available on linux")

// Command is unsupported off linux.
func Command(string, Spec) (*exec.Cmd, error) { return nil, errUnsupported }

// CommandUnisolated is unsupported off linux.
func CommandUnisolated(string, Spec) (*exec.Cmd, error) { return nil, errUnsupported }

// Started is a no-op off linux.
func Started(*exec.Cmd) error { return nil }

// PrepareDirs is unsupported off linux.
func PrepareDirs(Spec) error { return errUnsupported }

// Probe is unsupported off linux.
func Probe(bool) error { return errUnsupported }

// KillCgroup is a no-op off linux.
func KillCgroup(Spec) {}

// Cleanup is a no-op off linux.
func Cleanup(Spec) {}

// CgroupApplied is always false off linux.
func CgroupApplied(*exec.Cmd) bool { return false }

// CgroupLimitsAvailable is always false off linux.
func CgroupLimitsAvailable() bool { return false }

// RemoveStaleProbeCgroups is a no-op off linux.
func RemoveStaleProbeCgroups() {}

// DelegateCgroup is a no-op off linux.
func DelegateCgroup() error { return nil }

// LandlockABI is always 0 off linux.
func LandlockABI() int { return 0 }

// LandlockBindEnforced is always false off linux.
func LandlockBindEnforced() bool { return false }

// AttachBindFilter is unsupported off linux.
func AttachBindFilter(string) error { return errUnsupported }

// AttachSockFilter is unsupported off linux.
func AttachSockFilter(string) error { return errUnsupported }

// BindFilterSelf is unsupported off linux.
func BindFilterSelf(bool) error { return errUnsupported }

// BindFilterVerify is unsupported off linux.
func BindFilterVerify() error { return errUnsupported }

// BindFilterAvailable is unsupported off linux.
func BindFilterAvailable(string) error { return errUnsupported }
