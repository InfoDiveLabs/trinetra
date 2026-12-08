//go:build linux

package trinetra

import (
	"fmt"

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
