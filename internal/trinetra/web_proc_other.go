//go:build !linux

package trinetra

import "os/exec"

func setParentDeathSignal(*exec.Cmd) {}
