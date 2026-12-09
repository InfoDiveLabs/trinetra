package pluginsdktest

import (
	"encoding/json"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// ManifestJSON returns a minimal valid plugin.json for id, for Options.Manifest in tests.
func ManifestJSON(id string) []byte {
	b, err := json.Marshal(manifest.Manifest{
		Schema: manifest.ManifestSchema, ID: id, Name: id, Version: "1.0.0", Publisher: "test",
		HostAPI: "^" + protocol.HostAPIString(), Permissions: []manifest.Permission{}, Binaries: []manifest.Binary{},
	})
	if err != nil {
		panic(err)
	}
	return b
}
