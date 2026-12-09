//go:build !unix

package plugincheck

import "os/exec"

func killGroup(*exec.Cmd) {}
