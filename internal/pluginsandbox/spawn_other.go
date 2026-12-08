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

// Cleanup is a no-op off linux.
func Cleanup(Spec) {}

// CgroupApplied is always false off linux.
func CgroupApplied(*exec.Cmd) bool { return false }

// CgroupLimitsAvailable is always false off linux.
func CgroupLimitsAvailable() bool { return false }

// DelegateCgroup is a no-op off linux.
func DelegateCgroup() error { return nil }

// LandlockABI is always 0 off linux.
func LandlockABI() int { return 0 }

// LandlockBindEnforced is always false off linux.
func LandlockBindEnforced() bool { return false }
