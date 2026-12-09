package regtool

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
)

// CatalogOptions configures BuildCatalog.
type CatalogOptions struct {
	Dir         string // <name>@<major>/<minor>.json and meta.json per capability
	PluginsDir  string // plugin source dirs; their provides give each capability's providers
	Serial      int64
	IndexSerial int64
	Lifetime    time.Duration
	Now         time.Time
}

// BuildCatalog assembles the capability catalog from o.Dir and returns it with its encoded bytes.
func BuildCatalog(o CatalogOptions) (registry.CapCatalog, []byte, error) {
	var c registry.CapCatalog
	if o.Serial <= 0 || o.IndexSerial < 0 {
		return c, nil, errors.New("regtool: catalog serial must be positive and index serial non-negative")
	}
	if o.Lifetime <= 0 || o.Lifetime > registry.MaxIndexLifetime {
		return c, nil, fmt.Errorf("regtool: lifetime must be within (0, %s]", registry.MaxIndexLifetime)
	}
	providers, err := capability.ProvidersIn(o.PluginsDir)
	if err != nil {
		return c, nil, fmt.Errorf("regtool: %w", err)
	}
	ents, err := capability.ReadTree(o.Dir, providers)
	if err != nil {
		return c, nil, fmt.Errorf("regtool: catalog: %w", err)
	}
	c = registry.CapCatalog{
		Schema: registry.CapCatalogSchema, Serial: o.Serial, IndexSerial: o.IndexSerial,
		Issued:       o.Now.UTC().Format(time.RFC3339),
		Expires:      o.Now.Add(o.Lifetime).UTC().Format(time.RFC3339),
		Capabilities: []registry.CapEntry{},
	}
	for _, e := range ents {
		minors := make([]registry.CapMinor, len(e.Minors))
		for i, m := range e.Minors {
			minors[i] = registry.CapMinor{Minor: m.Minor, SHA256: m.SHA256, Contract: m.Contract}
		}
		c.Capabilities = append(c.Capabilities, registry.CapEntry{
			Capability: e.Capability, DefaultProvider: e.DefaultProvider, Providers: e.Providers, Minors: minors,
		})
	}
	sort.Slice(c.Capabilities, func(i, j int) bool { return c.Capabilities[i].Capability < c.Capabilities[j].Capability })
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return c, nil, err
	}
	b = append(b, '\n')
	if _, err := registry.DecodeCapCatalog(b); err != nil {
		return c, nil, err
	}
	return c, b, nil
}

// DirCatalog reads a capabilities source tree as an unsigned capability.Catalog.
func DirCatalog(dir, pluginsDir string) (capability.Catalog, error) {
	return capability.DirCatalog(dir, pluginsDir)
}
