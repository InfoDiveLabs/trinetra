// Command trinetra-plugin-sandboxprobe is the isolation conformance probe: it tries to escape its tier and publishes check_<name> = 1 (contained) or 0 (escaped).
package main

import (
	_ "embed"

	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/expect"
	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/probekit"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	probekit.Main(manifestJSON, expect.BaseChecks, true, collect)
}
