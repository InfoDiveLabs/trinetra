package pluginsdktest

import (
	"encoding/json"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// ManifestJSON returns a minimal valid plugin.json for id, for Options.Manifest in tests.
func ManifestJSON(id string) []byte {
	b, err := json.Marshal(plugin.Manifest{
		Schema: plugin.ManifestSchema, ID: id, Name: id, Version: "1.0.0", Publisher: "test",
		HostAPI: "^" + plugin.HostAPIString(), Permissions: []plugin.Permission{}, Binaries: []plugin.Binary{},
	})
	if err != nil {
		panic(err)
	}
	return b
}
