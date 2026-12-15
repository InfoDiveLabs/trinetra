// Command trinetra-plugin-sandboxnet is the conformance probe for a plugin that holds net.outbound without net.listen.
package main

import (
	_ "embed"

	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/expect"
	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/probekit"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	probekit.Main(manifestJSON, expect.NetChecks, false, collect)
}
