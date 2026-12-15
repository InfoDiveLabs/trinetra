package protocol

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func grantable(t *testing.T, ps ...manifest.Permission) {
	t.Helper()
	old := manifest.Permissions
	manifest.Permissions = append(append([]manifest.Permission(nil), old...), ps...)
	t.Cleanup(func() { manifest.Permissions = old })
}

func validManifest() manifest.Manifest {
	return manifest.Manifest{
		Schema: 1, ID: "demo", Name: "Demo", Version: "1.0.0", Publisher: "Acme", Description: "d",
		HostAPI: "^1.0", Permissions: []manifest.Permission{manifest.PermMetricsRead},
		Binaries: []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: hex64, Size: 10}},
		ConfigSchema: &manifest.ConfigSchema{Type: "object", Properties: map[string]*manifest.SchemaProp{
			"url": {Type: "string", Title: "URL"},
		}},
		Contributes: manifest.Contributes{
			Slots:   []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "main", Title: "Main"}},
			Actions: []manifest.ActionDecl{{ID: "go", Label: "Go", MinRole: manifest.RoleAdmin}},
			Files:   []manifest.FileDecl{{Name: "x.json", Title: "X", ContentType: "application/json"}},
		},
	}
}

func capsManifest() manifest.Manifest {
	m := validManifest()
	m.HostAPI = "^1.2"
	m.Provides = []string{"checks@1"}
	m.Contracts = map[string]string{"checks@1": hex64}
	m.Requires = []manifest.Requirement{{Capability: "notes@1.1"}, {Capability: "stats@2", Optional: true}}
	return m
}

func ticketed(t *testing.T, ps manifest.PermScope, perms ...manifest.Permission) manifest.Manifest {
	t.Helper()
	grantable(t, manifest.PermDockerControl, manifest.PermCommandsRun, manifest.PermLogsJournal, manifest.PermCertsRead, manifest.PermDockerPrune, manifest.PermProcRead, manifest.PermCronRead)
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = append([]manifest.Permission{manifest.PermMetricsRead}, perms...)
	if len(perms) == 0 {
		m.Permissions = append(m.Permissions, manifest.PermDockerControl)
	}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{m.Permissions[len(m.Permissions)-1]: ps}
	return m
}

func scoped(perms []manifest.Permission, logs []string, res *manifest.Resources) manifest.Manifest {
	m := validManifest()
	m.HostAPI = "^1.2"
	m.Permissions = perms
	m.LogFiles = logs
	m.Resources = res
	return m
}
