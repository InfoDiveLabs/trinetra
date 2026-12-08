//go:build linux

package trinetra

import (
	"fmt"

	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
)

func runPluginExec(probe bool) int {
	enter := pluginsandbox.Enter
	if probe {
		enter = pluginsandbox.EnterProbe
	}
	if err := enter(); err != nil {
		fmt.Fprintf(stderr, "trinetra plugin-exec: %v\n", err)
		return 1
	}
	return 0
}
