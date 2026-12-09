package capability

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

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// Entry is one capability (name@major) read from a catalog tree.
type Entry struct {
	Capability      string
	DefaultProvider string
	Providers       []string
	Minors          []Minor
}

// Minor is one contract minor of an Entry; SHA256 is the contract's Hash.
type Minor struct {
	Minor    int
	SHA256   string
	Contract Contract
}

type capMeta struct {
	DefaultProvider string `json:"default_provider"`
}

// ProvidersIn maps each capability to the sorted ids of the plugins under pluginsDir that provide it; only */plugin.json is read.
func ProvidersIn(pluginsDir string) (map[string][]string, error) {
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
			return nil, fmt.Errorf("%s: %w", mp, err)
		}
		if len(m.Provides) == 0 {
			continue
		}
		if !manifest.IDPattern.MatchString(m.ID) {
			return nil, fmt.Errorf("%s: bad plugin id %q", mp, m.ID)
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

func decodeLoose(b []byte) (manifest.Manifest, error) {
	var m manifest.Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("manifest: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return m, errors.New("manifest: trailing bytes after the JSON document")
	}
	return m, nil
}

// ReadTree reads <name>@<major>/<minor>.json and meta.json per capability under capDir, checks them against providers and returns the entries sorted by capability.
func ReadTree(capDir string, providers map[string][]string) ([]Entry, error) {
	ents, err := os.ReadDir(capDir)
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, e := range ents {
		if !e.IsDir() {
			return nil, fmt.Errorf("unexpected file %q", e.Name())
		}
		entry, err := readEntry(filepath.Join(capDir, e.Name()), e.Name(), providers[e.Name()])
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Capability < out[j].Capability })
	return out, nil
}

func readEntry(dir, key string, providers []string) (Entry, error) {
	e := Entry{Capability: key, Providers: providers, Minors: []Minor{}}
	if _, err := manifest.ParseCapKey(key); err != nil {
		return e, fmt.Errorf("directory %q: %w", key, err)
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
			return e, fmt.Errorf("%s: unexpected entry %q", key, name)
		}
		if name == "meta.json" {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return e, err
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&meta); err != nil {
				return e, fmt.Errorf("%s/meta.json: %w", key, err)
			}
			if _, err := dec.Token(); !errors.Is(err, io.EOF) {
				return e, fmt.Errorf("%s/meta.json: trailing bytes", key)
			}
			haveMeta = true
			continue
		}
		n, ok := strings.CutSuffix(name, ".json")
		minor, err := strconv.Atoi(n)
		if !ok || err != nil || minor < 0 || strconv.Itoa(minor) != n {
			return e, fmt.Errorf("%s: unexpected file %q", key, name)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return e, err
		}
		c, err := ParseContract(b)
		if err != nil {
			return e, fmt.Errorf("%s/%s: %w", key, name, err)
		}
		if c.Capability != key || c.Minor != minor {
			return e, fmt.Errorf("%s/%s declares %s minor %d", key, name, c.Capability, c.Minor)
		}
		e.Minors = append(e.Minors, Minor{Minor: minor, SHA256: c.Hash(), Contract: c})
	}
	if len(e.Minors) == 0 {
		return e, fmt.Errorf("%s has no contract files", key)
	}
	sort.Slice(e.Minors, func(i, j int) bool { return e.Minors[i].Minor < e.Minors[j].Minor })
	for i := 1; i < len(e.Minors); i++ {
		if err := Compatible(e.Minors[i-1].Contract, e.Minors[i].Contract); err != nil {
			return e, fmt.Errorf("%s minor %d: %w", key, e.Minors[i].Minor, err)
		}
	}
	if !haveMeta || meta.DefaultProvider == "" {
		return e, fmt.Errorf("%s/meta.json needs a default_provider", key)
	}
	if !slices.Contains(providers, meta.DefaultProvider) {
		return e, fmt.Errorf("%s: default provider %q is not a plugin providing it", key, meta.DefaultProvider)
	}
	e.DefaultProvider = meta.DefaultProvider
	return e, nil
}

type dirCatalog []Entry

// DirCatalog reads a capabilities source tree as an unsigned Catalog; a default provider counts as verified when its source is one of the plugins in pluginsDir.
func DirCatalog(capDir, pluginsDir string) (Catalog, error) {
	providers, err := ProvidersIn(pluginsDir)
	if err != nil {
		return nil, err
	}
	ents, err := ReadTree(capDir, providers)
	if err != nil {
		return nil, err
	}
	return dirCatalog(ents), nil
}

func (d dirCatalog) entry(key string) (Entry, bool) {
	for _, e := range d {
		if e.Capability == key {
			return e, true
		}
	}
	return Entry{}, false
}

func (d dirCatalog) Contract(key string, minor int) (Contract, string, bool) {
	if e, ok := d.entry(key); ok {
		for _, m := range e.Minors {
			if m.Minor == minor {
				return m.Contract, m.SHA256, true
			}
		}
	}
	return Contract{}, "", false
}

func (d dirCatalog) DefaultProvider(key string) (string, bool, bool) {
	e, ok := d.entry(key)
	return e.DefaultProvider, ok && slices.Contains(e.Providers, e.DefaultProvider), ok
}

func (d dirCatalog) Providers(key string) []string {
	e, _ := d.entry(key)
	return slices.Clone(e.Providers)
}
