package trinetra

import (
	"fmt"
	"path/filepath"

	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
)

const pluginDataRoot = "/var/lib/trinetra-plugins"

type execMode int

const (
	execJail execMode = iota
	execProbe
	execUnisolated
)

// cmdPluginExec is the namespace launcher child: it reads its Spec from the environment, jails itself and execs the plugin. "--probe" stops before the exec.
func cmdPluginExec(args []string) int {
	switch {
	case len(args) == 0:
		return runPluginExec(execJail)
	case len(args) == 1 && args[0] == "--probe":
		return runPluginExec(execProbe)
	case len(args) == 1 && args[0] == "--weak":
		return runPluginExec(execUnisolated)
	case len(args) == 1 && args[0] == "--probe-noop":
		return 0
	case len(args) == 1 && (args[0] == "--bind-filter" || args[0] == "--sock-filter"):
		return reportExecErr(pluginsandbox.BindFilterSelf(args[0] == "--bind-filter"))
	case len(args) == 1 && args[0] == "--bind-verify":
		return reportExecErr(pluginsandbox.BindFilterVerify())
	case len(args) == 2 && args[0] == "--nnp" && filepath.IsAbs(args[1]):
		return reportExecErr(execNoNewPrivs(args[1]))
	}
	fmt.Fprintln(stderr, "usage: trinetra plugin-exec [--probe|--weak|--probe-noop|--bind-filter|--sock-filter|--bind-verify|--nnp <binary>]")
	return 2
}

func reportExecErr(err error) int {
	if err != nil {
		fmt.Fprintln(stderr, "plugin-exec:", err)
		return 1
	}
	return 0
}
