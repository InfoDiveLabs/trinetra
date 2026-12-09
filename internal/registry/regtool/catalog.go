package regtool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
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

type capMeta struct {
	DefaultProvider string `json:"default_provider"`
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
	providers, err := providersByCapability(o.PluginsDir)
	if err != nil {
		return c, nil, err
	}
	ents, err := os.ReadDir(o.Dir)
	if err != nil {
		return c, nil, err
	}
	c = registry.CapCatalog{
		Schema: registry.CapCatalogSchema, Serial: o.Serial, IndexSerial: o.IndexSerial,
		Issued:       o.Now.UTC().Format(time.RFC3339),
		Expires:      o.Now.Add(o.Lifetime).UTC().Format(time.RFC3339),
		Capabilities: []registry.CapEntry{},
	}
	for _, e := range ents {
		if !e.IsDir() {
			return c, nil, fmt.Errorf("regtool: catalog: unexpected file %q", e.Name())
		}
		entry, err := buildCapEntry(filepath.Join(o.Dir, e.Name()), e.Name(), providers[e.Name()])
		if err != nil {
			return c, nil, err
		}
		c.Capabilities = append(c.Capabilities, entry)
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

func buildCapEntry(dir, key string, providers []string) (registry.CapEntry, error) {
	e := registry.CapEntry{Capability: key, Providers: providers, Minors: []registry.CapMinor{}}
	if _, err := manifest.ParseCapKey(key); err != nil {
		return e, fmt.Errorf("regtool: catalog: directory %q: %w", key, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return e, err
	}
	var meta capMeta
	haveMeta := false
	for _, f := range files {
		name := f.Name()
		if !f.Type().IsRegular() {
			return e, fmt.Errorf("regtool: catalog: %s: unexpected entry %q", key, name)
		}
		if name == "meta.json" {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return e, err
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&meta); err != nil {
				return e, fmt.Errorf("regtool: catalog: %s/meta.json: %w", key, err)
			}
			if _, err := dec.Token(); !errors.Is(err, io.EOF) {
				return e, fmt.Errorf("regtool: catalog: %s/meta.json: trailing bytes", key)
			}
			haveMeta = true
			continue
		}
		n, ok := strings.CutSuffix(name, ".json")
		minor, err := strconv.Atoi(n)
		if !ok || err != nil || minor < 0 || strconv.Itoa(minor) != n {
			return e, fmt.Errorf("regtool: catalog: %s: unexpected file %q", key, name)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return e, err
		}
		c, err := capability.ParseContract(b)
		if err != nil {
			return e, fmt.Errorf("regtool: catalog: %s/%s: %w", key, name, err)
		}
		if c.Capability != key || c.Minor != minor {
			return e, fmt.Errorf("regtool: catalog: %s/%s declares %s minor %d", key, name, c.Capability, c.Minor)
		}
		e.Minors = append(e.Minors, registry.CapMinor{Minor: minor, SHA256: c.Hash(), Contract: c})
	}
	if len(e.Minors) == 0 {
		return e, fmt.Errorf("regtool: catalog: %s has no contract files", key)
	}
	sort.Slice(e.Minors, func(i, j int) bool { return e.Minors[i].Minor < e.Minors[j].Minor })
	for i := 1; i < len(e.Minors); i++ {
		if err := capability.Compatible(e.Minors[i-1].Contract, e.Minors[i].Contract); err != nil {
			return e, fmt.Errorf("regtool: catalog: %s minor %d: %w", key, e.Minors[i].Minor, err)
		}
	}
	if !haveMeta || meta.DefaultProvider == "" {
		return e, fmt.Errorf("regtool: catalog: %s/meta.json needs a default_provider", key)
	}
	if !slices.Contains(providers, meta.DefaultProvider) {
		return e, fmt.Errorf("regtool: catalog: %s: default provider %q is not a plugin providing it", key, meta.DefaultProvider)
	}
	e.DefaultProvider = meta.DefaultProvider
	return e, nil
}

func providersByCapability(pluginsDir string) (map[string][]string, error) {
	out := map[string][]string{}
	if pluginsDir == "" {
		return out, nil
	}
	manifests, err := filepath.Glob(filepath.Join(pluginsDir, "*", "plugin.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(manifests)
	for _, mp := range manifests {
		raw, err := os.ReadFile(mp)
		if err != nil {
			return nil, err
		}
		m, err := decodeLoose(raw)
		if err != nil {
			return nil, fmt.Errorf("regtool: %s: %w", mp, err)
		}
		if len(m.Provides) == 0 {
			continue
		}
		if !manifest.IDPattern.MatchString(m.ID) {
			return nil, fmt.Errorf("regtool: %s: bad plugin id %q", mp, m.ID)
		}
		for _, k := range m.Provides {
			if !slices.Contains(out[k], m.ID) {
				out[k] = append(out[k], m.ID)
			}
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out, nil
}

type dirCatalog struct{ c registry.CapCatalog }

// DirCatalog reads a capabilities source tree as an unsigned capability.Catalog; a default provider counts as verified when its source is one of the plugins in pluginsDir, since those are what the registry publishes.
func DirCatalog(dir, pluginsDir string) (capability.Catalog, error) {
	c, _, err := BuildCatalog(CatalogOptions{Dir: dir, PluginsDir: pluginsDir, Serial: 1, Lifetime: time.Hour, Now: time.Now()})
	if err != nil {
		return nil, err
	}
	return dirCatalog{c}, nil
}

func (d dirCatalog) entry(key string) (registry.CapEntry, bool) {
	for _, e := range d.c.Capabilities {
		if e.Capability == key {
			return e, true
		}
	}
	return registry.CapEntry{}, false
}

func (d dirCatalog) Contract(key string, minor int) (capability.Contract, string, bool) {
	if e, ok := d.entry(key); ok {
		for _, m := range e.Minors {
			if m.Minor == minor {
				return m.Contract, m.SHA256, true
			}
		}
	}
	return capability.Contract{}, "", false
}

func (d dirCatalog) DefaultProvider(key string) (string, bool, bool) {
	e, ok := d.entry(key)
	return e.DefaultProvider, ok && slices.Contains(e.Providers, e.DefaultProvider), ok
}

func (d dirCatalog) Providers(key string) []string {
	e, _ := d.entry(key)
	return slices.Clone(e.Providers)
}
