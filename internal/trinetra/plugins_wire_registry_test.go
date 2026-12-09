package trinetra

import (
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestWireRegistrySetsRegistry(t *testing.T) {
	cfg := &config.Config{}
	d := &pluginDeps{stateDir: filepath.Join(t.TempDir(), "state"), getCfg: func() *config.Config { return cfg }}
	wireRegistry(d)
	if d.registry == nil {
		t.Fatal("registry not set")
	}
	if len(d.starts) != 1 || len(d.stops) != 1 {
		t.Fatalf("starts=%d stops=%d", len(d.starts), len(d.stops))
	}
	if _, ok := d.registry.(*registry.Registry); !ok {
		t.Fatalf("registry is %T", d.registry)
	}
	cat, err := d.registry.Catalog(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Keys().Pointer) == 0 && cat.Error != protocol.ErrNoRegistryKeys.Error() {
		t.Fatalf("no-keys build should explain: %+v", cat)
	}
	d.stops[0]()
}

func TestWireRegistryInstalledFlagsFollowLifecycle(t *testing.T) {
	d := &pluginDeps{lifecycle: listFake{{ID: "uptime", Version: "1.0.0"}}}
	if got := installedVersions(d); got["uptime"] != "1.0.0" || len(got) != 1 {
		t.Fatalf("installed = %v", got)
	}
}

type listFake []plugin.Installed

func (l listFake) List() ([]plugin.Status, error) {
	out := make([]plugin.Status, len(l))
	for i, in := range l {
		out[i] = plugin.Status{Installed: in}
	}
	return out, nil
}
func (listFake) Get(string) (plugin.Status, error) { return plugin.Status{}, nil }
func (listFake) Install(plugin.InstallRequest) (plugin.InstallResult, error) {
	return plugin.InstallResult{}, nil
}
func (listFake) SetTargets(plugin.SetTargetsRequest) error                  { return nil }
func (listFake) Enable(plugin.EnableRequest) error                          { return nil }
func (listFake) Disable(string, string, string) error                       { return nil }
func (listFake) Remove(string, string, string) error                        { return nil }
func (listFake) Update(plugin.UpdateRequest) ([]plugin.UpdateResult, error) { return nil, nil }
func (listFake) SetConfig(plugin.SetConfigRequest) error                    { return nil }
func (listFake) Config(string) (plugin.RedactedConfig, error)               { return plugin.RedactedConfig{}, nil }
func (listFake) File(string, string) (manifest.FileDecl, []byte, error) {
	return manifest.FileDecl{}, nil, nil
}
func (listFake) PackageFile(string) (plugin.PackageInfo, error) { return plugin.PackageInfo{}, nil }
func (listFake) DevAttach(plugin.DevRequest) (plugin.DevSession, error) {
	return plugin.DevSession{}, nil
}
func (listFake) DevDetach(string) error                  { return nil }
func (listFake) Bind(plugin.BindRequest) error           { return nil }
func (listFake) Plan(string) (plugin.InstallPlan, error) { return plugin.InstallPlan{}, nil }
func (listFake) RemoveForce(string, string, string) ([]string, error) {
	return nil, nil
}

type catalogRegistry struct {
	plugin.Registry
	verifiedDefault
}

type verifiedDefault struct{}

func (verifiedDefault) Contract(string, int) (capability.Contract, string, bool) {
	return capability.Contract{}, "", false
}
func (verifiedDefault) DefaultProvider(string) (string, bool, bool) { return "uptime", true, true }
func (verifiedDefault) Providers(string) []string                   { return []string{"uptime"} }

func TestCatalogOfFollowsRegistry(t *testing.T) {
	if catalogOf(nil) != nil || catalogOf(listRegistryOnly{}) != nil {
		t.Fatal("catalog without a registry catalog")
	}
	var nilReg *registry.Registry
	if catalogOf(nilReg) != nil {
		t.Fatal("typed nil registry produced a catalog")
	}
	c := catalogOf(catalogRegistry{})
	if c == nil {
		t.Fatal("registry catalog not exposed")
	}
	if id, verified, ok := c.DefaultProvider("checks@1"); id != "uptime" || !verified || !ok {
		t.Fatalf("%s %v %v", id, verified, ok)
	}
	d := &pluginDeps{stateDir: filepath.Join(t.TempDir(), "state"), getCfg: func() *config.Config { return &config.Config{} }}
	wireRegistry(d)
	defer d.stops[0]()
	if _, ok := catalogOf(d.registry).(*registry.Registry); !ok {
		t.Fatalf("real registry is not exposed as the catalog: %T", catalogOf(d.registry))
	}
}

type listRegistryOnly struct{ plugin.Registry }
