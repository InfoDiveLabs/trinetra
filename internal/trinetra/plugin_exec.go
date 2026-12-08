package trinetra

import "fmt"

const pluginDataRoot = "/var/lib/trinetra-plugins"

// cmdPluginExec is the namespace launcher child: it reads its Spec from the environment, jails itself and execs the plugin. "--probe" stops before the exec.
func cmdPluginExec(args []string) int {
	switch {
	case len(args) == 0:
		return runPluginExec(false)
	case len(args) == 1 && args[0] == "--probe":
		return runPluginExec(true)
	case len(args) == 1 && args[0] == "--probe-noop":
		return 0
	}
	fmt.Fprintln(stderr, "usage: trinetra plugin-exec [--probe|--probe-noop]")
	return 2
}
