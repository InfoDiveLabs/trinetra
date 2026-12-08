//go:build !linux

package trinetra

import "fmt"

func runPluginExec(bool) int {
	fmt.Fprintln(stderr, "trinetra plugin-exec: the sandboxed launcher is only available on linux")
	return 1
}
