package trinetra

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

func TestSmartSkippedWhenSmartctlMissing(t *testing.T) {
	sudoCalled := false
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		switch name {
		case "smartctl":
			return nil, &exec.Error{Name: "smartctl", Err: exec.ErrNotFound}
		case "sudo":
			if len(args) > 0 && args[0] == "smartctl" {
				sudoCalled = true
				return nil, errors.New("exit status 1")
			}
		}
		return nil, errNotExist
	}}
	origDial := connDial
	connDial = func(string) bool { return true }
	defer func() { connDial = origDial }()

	snap := collectSlow(x, fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)

	if msg, ok := snap.CollectorErrors["smart"]; ok {
		t.Errorf("CollectorErrors[smart] = %q, want none when smartctl is not installed", msg)
	}
	if snap.collectorsAttempted["smart"] {
		t.Error("smart marked attempted, want skipped when smartctl is not installed")
	}
	if !sudoCalled {
		t.Error("sudo smartctl not tried, want the sudo fallback kept for a binary only on root's PATH")
	}
}

func TestSmartStillFailsWhenSmartctlErrors(t *testing.T) {
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name == "smartctl" || name == "sudo" {
			return nil, errors.New("exit status 2")
		}
		return nil, errNotExist
	}}
	origDial := connDial
	connDial = func(string) bool { return true }
	defer func() { connDial = origDial }()

	snap := collectSlow(x, fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)

	if _, ok := snap.CollectorErrors["smart"]; !ok {
		t.Error("CollectorErrors[smart] missing, want an error when an installed smartctl fails")
	}
}
