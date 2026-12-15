// Package capability defines capability contracts: the named, versioned series and services a plugin can provide to others.
package capability

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	MaxContractBytes      = 64 << 10
	MaxContractsPerPlugin = manifest.MaxContractsPerPlugin
	MaxResolveDepth       = 3

	maxMinor    = 9999
	maxDeclared = 64
)

var methodPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ReadPermissions are the only permissions a contract may require at its top level.
var ReadPermissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermAlertsRead, manifest.PermDockerRead,
	manifest.PermLogsRead, manifest.PermFleetRead, manifest.PermHWGPU}

// SeriesDecl declares one metric series pattern a provider publishes; Since is the minor that added it.
type SeriesDecl struct {
	Pattern     string `json:"pattern"`
	Unit        string `json:"unit,omitempty"`
	Description string `json:"description,omitempty"`
	Since       int    `json:"since,omitempty"`
}

// ServiceDecl declares one method a provider serves.
type ServiceDecl struct {
	Method              string                `json:"method"`
	Description         string                `json:"description,omitempty"`
	Since               int                   `json:"since,omitempty"`
	RequiresPermissions []manifest.Permission `json:"requires_permissions,omitempty"`
	Request             *Schema               `json:"request"`
	Response            *Schema               `json:"response"`
}

// Contract is the machine-checked interface of one capability at one minor version.
type Contract struct {
	Capability          string                `json:"capability"`
	Minor               int                   `json:"minor"`
	Title               string                `json:"title"`
	Description         string                `json:"description,omitempty"`
	RequiresPermissions []manifest.Permission `json:"requires_permissions,omitempty"`
	Series              []SeriesDecl          `json:"series,omitempty"`
	Services            []ServiceDecl         `json:"services,omitempty"`
}

// ParseContract strictly decodes and validates a contract file.
func ParseContract(b []byte) (Contract, error) {
	var c Contract
	if len(b) > MaxContractBytes {
		return c, fmt.Errorf("contract: larger than %d bytes", MaxContractBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Contract{}, fmt.Errorf("contract: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Contract{}, errors.New("contract: trailing bytes after the JSON document")
	}
	if err := c.validate(); err != nil {
		return Contract{}, fmt.Errorf("contract %s: %w", c.Capability, err)
	}
	return c, nil
}

func checkPerms(list []manifest.Permission, allowed func(manifest.Permission) bool) error {
	seen := map[manifest.Permission]bool{}
	for _, p := range list {
		if !allowed(p) {
			return fmt.Errorf("permission %q is not allowed here", p)
		}
		if seen[p] {
			return fmt.Errorf("permission %q is listed twice", p)
		}
		seen[p] = true
	}
	return nil
}

func (c Contract) validate() error {
	if _, err := manifest.ParseCapKey(c.Capability); err != nil {
		return err
	}
	if c.Minor < 0 || c.Minor > maxMinor {
		return fmt.Errorf("minor must be 0-%d", maxMinor)
	}
	if !runesIn(c.Title, 1, 64) || !runesIn(c.Description, 0, 280) {
		return errors.New("title must be 1-64 and description at most 280 characters")
	}
	if err := checkPerms(c.RequiresPermissions, func(p manifest.Permission) bool { return slices.Contains(ReadPermissions, p) }); err != nil {
		return fmt.Errorf("requires_permissions: %w (contract level allows only read permissions)", err)
	}
	if len(c.Series) > maxDeclared || len(c.Services) > maxDeclared {
		return fmt.Errorf("at most %d series and %d services", maxDeclared, maxDeclared)
	}
	patterns := map[string]bool{}
	for _, s := range c.Series {
		if err := checkPattern(s.Pattern); err != nil {
			return err
		}
		if patterns[s.Pattern] {
			return fmt.Errorf("series %q is declared twice", s.Pattern)
		}
		for other := range patterns {
			if patternsOverlap(other, s.Pattern) {
				return fmt.Errorf("series %q and %q overlap", other, s.Pattern)
			}
		}
		patterns[s.Pattern] = true
		if !runesIn(s.Unit, 0, 16) || !runesIn(s.Description, 0, 200) {
			return fmt.Errorf("series %q: unit or description is too long", s.Pattern)
		}
		if s.Since < 0 || s.Since > c.Minor {
			return fmt.Errorf("series %q: since %d is outside 0-%d", s.Pattern, s.Since, c.Minor)
		}
	}
	methods := map[string]bool{}
	for _, s := range c.Services {
		if !methodPattern.MatchString(s.Method) {
			return fmt.Errorf("method %q is invalid", s.Method)
		}
		if methods[s.Method] {
			return fmt.Errorf("method %q is declared twice", s.Method)
		}
		methods[s.Method] = true
		if !runesIn(s.Description, 0, 200) {
			return fmt.Errorf("method %q: description is too long", s.Method)
		}
		if s.Since < 0 || s.Since > c.Minor {
			return fmt.Errorf("method %q: since %d is outside 0-%d", s.Method, s.Since, c.Minor)
		}
		if err := checkPerms(s.RequiresPermissions, manifest.Permission.Known); err != nil {
			return fmt.Errorf("method %q: requires_permissions: %w", s.Method, err)
		}
		if s.Request == nil || s.Response == nil {
			return fmt.Errorf("method %q: request and response schemas are required", s.Method)
		}
		if err := s.Request.check(1); err != nil {
			return fmt.Errorf("method %q request: %w", s.Method, err)
		}
		if err := s.Response.check(1); err != nil {
			return fmt.Errorf("method %q response: %w", s.Method, err)
		}
	}
	return nil
}

// Hash is the hex sha256 of the contract's canonical JSON (struct field order, compact, no HTML escaping); manifests pin it, so the struct layout is the wire format.
func (c Contract) Hash() string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(c)
	sum := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	return hex.EncodeToString(sum[:])
}

// Method returns the declaration of a service method.
func (c Contract) Method(name string) (ServiceDecl, bool) {
	for _, s := range c.Services {
		if s.Method == name {
			return s, true
		}
	}
	return ServiceDecl{}, false
}

// ReadDir parses every <name>@<major>.json in dir into contracts and raw bytes keyed by "name@major"; a missing dir is empty.
func ReadDir(dir string) (map[string]Contract, map[string][]byte, error) {
	contracts, raw := map[string]Contract{}, map[string][]byte{}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return contracts, raw, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range ents {
		name := e.Name()
		key, isJSON := trimJSON(name)
		if !isJSON || !e.Type().IsRegular() {
			return nil, nil, fmt.Errorf("contracts: unexpected entry %q", name)
		}
		if _, err := manifest.ParseCapKey(key); err != nil {
			return nil, nil, fmt.Errorf("contracts: file %q: %w", name, err)
		}
		b, err := readCapped(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, fmt.Errorf("contracts: %s: %w", name, err)
		}
		c, err := ParseContract(b)
		if err != nil {
			return nil, nil, err
		}
		if c.Capability != key {
			return nil, nil, fmt.Errorf("contracts: file %q declares %s", name, c.Capability)
		}
		contracts[key], raw[key] = c, b
	}
	return contracts, raw, nil
}

func trimJSON(name string) (string, bool) {
	const ext = ".json"
	if len(name) <= len(ext) || name[len(name)-len(ext):] != ext {
		return "", false
	}
	return name[:len(name)-len(ext)], true
}

func readCapped(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxContractBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxContractBytes {
		return nil, fmt.Errorf("larger than %d bytes", MaxContractBytes)
	}
	return b, nil
}

// CheckPins verifies that the contracts are exactly the provided set and that each hash equals the manifest's pin.
func CheckPins(m manifest.Manifest, contracts map[string]Contract) error {
	for _, p := range m.Provides {
		c, ok := contracts[p]
		if !ok {
			return fmt.Errorf("plugin %s provides %s but ships no contract for it", m.ID, p)
		}
		if c.Hash() != m.Contracts[p] {
			return fmt.Errorf("plugin %s: contract for %s does not match the hash pinned by the manifest", m.ID, p)
		}
	}
	return checkExact(m, contracts)
}

func checkExact(m manifest.Manifest, contracts map[string]Contract) error {
	for k := range contracts {
		if !slices.Contains(m.Provides, k) {
			return fmt.Errorf("plugin %s ships a contract for %s but does not provide it", m.ID, k)
		}
	}
	for _, p := range m.Provides {
		if _, ok := contracts[p]; !ok {
			return fmt.Errorf("plugin %s provides %s but ships no contract for it", m.ID, p)
		}
	}
	return nil
}

// CheckProvided is CheckPins without the hash pin, for dev sessions.
func CheckProvided(m manifest.Manifest, contracts map[string]Contract) error {
	return checkExact(m, contracts)
}
