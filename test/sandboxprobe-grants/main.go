// Command trinetra-plugin-sandboxgrants is the conformance probe for granted capabilities: log files, ping and raised limits.
package main

import (
	_ "embed"

	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/expect"
	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/probekit"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	probekit.Main(manifestJSON, expect.GrantsChecks, false, collect)
}
