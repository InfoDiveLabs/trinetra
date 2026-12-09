package registry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	CapCatalogSchema   = 1
	MaxCapCatalogBytes = 4 << 20

	maxCapEntries   = 256
	maxCapProviders = 64
	maxCapMinors    = 64
)

var (
	ErrCapRollback       = errors.New("registry: capability catalog serial is older than the last one seen")
	ErrCapExpired        = errors.New("registry: capability catalog has expired")
	ErrCapOlderThanIndex = errors.New("registry: capability catalog was built against an older index")
)

// CapCatalog is the signed capability catalog (capabilities.json).
type CapCatalog struct {
	Schema       int        `json:"schema"`
	Serial       int64      `json:"serial"`
	IndexSerial  int64      `json:"index_serial"`
	Issued       string     `json:"issued"`
	Expires      string     `json:"expires"`
	Capabilities []CapEntry `json:"capabilities"`
}

// CapEntry is one capability (name@major) with its providers and published contract minors.
type CapEntry struct {
	Capability      string     `json:"capability"`
	DefaultProvider string     `json:"default_provider"`
	Providers       []string   `json:"providers"`
	Minors          []CapMinor `json:"minors"`
}

// CapMinor is one published contract minor; SHA256 is the contract's Hash.
type CapMinor struct {
	Minor    int                 `json:"minor"`
	SHA256   string              `json:"sha256"`
	Contract capability.Contract `json:"contract"`
}

// CapState is the persisted anti-rollback record for the last accepted catalog.
type CapState struct {
	LastSerial int64  `json:"last_serial"`
	LastSHA256 string `json:"last_sha256"`
}

// LoadCapState reads path; a missing file yields the zero CapState.
func LoadCapState(path string) (CapState, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return CapState{}, nil
	}
	if err != nil {
		return CapState{}, err
	}
	var st CapState
	if err := json.Unmarshal(b, &st); err != nil {
		return CapState{}, err
	}
	return st, nil
}

// SaveCapState writes st atomically with mode 0600.
func SaveCapState(path string, st CapState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return update.WriteFileAtomic(path, b, 0o600)
}

// DecodeCapCatalog strictly decodes and validates a catalog document.
func DecodeCapCatalog(b []byte) (CapCatalog, error) {
	var c CapCatalog
	if len(b) > MaxCapCatalogBytes {
		return c, fmt.Errorf("registry: capability catalog larger than %d bytes", MaxCapCatalogBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return CapCatalog{}, fmt.Errorf("registry: capability catalog: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return CapCatalog{}, errors.New("registry: capability catalog: trailing bytes after the JSON document")
	}
	if err := c.validate(); err != nil {
		return CapCatalog{}, err
	}
	return c, nil
}

func (c CapCatalog) validate() error {
	if c.Schema != CapCatalogSchema {
		return fmt.Errorf("registry: capability catalog schema %d is not supported", c.Schema)
	}
	if c.Serial < 0 || c.IndexSerial < 0 {
		return errors.New("registry: capability catalog serial is negative")
	}
	issued, err := time.Parse(time.RFC3339, c.Issued)
	if err != nil {
		return fmt.Errorf("registry: capability catalog issued: %w", err)
	}
	expires, err := time.Parse(time.RFC3339, c.Expires)
	if err != nil {
		return fmt.Errorf("registry: capability catalog expires: %w", err)
	}
	if !expires.After(issued) {
		return errors.New("registry: capability catalog expires before it is issued")
	}
	if len(c.Capabilities) > maxCapEntries {
		return fmt.Errorf("registry: capability catalog lists more than %d capabilities", maxCapEntries)
	}
	seen := map[string]bool{}
	for _, e := range c.Capabilities {
		if seen[e.Capability] {
			return fmt.Errorf("registry: capability catalog: duplicate capability %q", e.Capability)
		}
		seen[e.Capability] = true
		if err := e.validate(); err != nil {
			return fmt.Errorf("registry: capability catalog: %s: %w", e.Capability, err)
		}
	}
	return nil
}

func (e CapEntry) validate() error {
	if _, err := manifest.ParseCapKey(e.Capability); err != nil {
		return err
	}
	if len(e.Providers) == 0 || len(e.Providers) > maxCapProviders {
		return fmt.Errorf("needs between 1 and %d providers", maxCapProviders)
	}
	seen := map[string]bool{}
	for _, p := range e.Providers {
		if !manifest.IDPattern.MatchString(p) {
			return fmt.Errorf("bad provider id %q", p)
		}
		if seen[p] {
			return fmt.Errorf("duplicate provider %q", p)
		}
		seen[p] = true
	}
	if !seen[e.DefaultProvider] {
		return fmt.Errorf("default provider %q is not a listed provider", e.DefaultProvider)
	}
	if len(e.Minors) == 0 || len(e.Minors) > maxCapMinors {
		return fmt.Errorf("needs between 1 and %d contract minors", maxCapMinors)
	}
	prev := -1
	for _, m := range e.Minors {
		if m.Minor <= prev {
			return errors.New("minors must be unique and ascending")
		}
		prev = m.Minor
		if m.Contract.Capability != e.Capability || m.Contract.Minor != m.Minor {
			return fmt.Errorf("minor %d: contract is %s minor %d", m.Minor, m.Contract.Capability, m.Contract.Minor)
		}
		if !sha256Hex.MatchString(m.SHA256) {
			return fmt.Errorf("minor %d: sha256 must be 64 lowercase hex characters", m.Minor)
		}
		raw, err := json.Marshal(m.Contract)
		if err != nil {
			return err
		}
		if _, err := capability.ParseContract(raw); err != nil {
			return fmt.Errorf("minor %d: %w", m.Minor, err)
		}
		if got := m.Contract.Hash(); got != m.SHA256 {
			return fmt.Errorf("minor %d: sha256 %s does not match the contract's hash %s", m.Minor, m.SHA256, got)
		}
	}
	return nil
}

// VerifyCapCatalog checks the pointer-key signature (plugin.CapabilitiesSigPrefix), contents, lifetime, expiry, serial against st and IndexSerial against indexSerial.
func VerifyCapCatalog(keys update.KeySet, b, sig []byte, now time.Time, st CapState, indexSerial int64) (CapCatalog, CapState, error) {
	if err := verifySig(keys.Pointer, plugin.CapabilitiesSigPrefix, b, sig); err != nil {
		return CapCatalog{}, st, err
	}
	c, err := DecodeCapCatalog(b)
	if err != nil {
		return CapCatalog{}, st, err
	}
	issued, _ := time.Parse(time.RFC3339, c.Issued)
	expires, _ := time.Parse(time.RFC3339, c.Expires)
	if expires.Sub(issued) > MaxIndexLifetime+clockSkew {
		return CapCatalog{}, st, fmt.Errorf("registry: capability catalog lifetime exceeds %s", MaxIndexLifetime)
	}
	if issued.After(now.Add(clockSkew)) {
		return CapCatalog{}, st, errors.New("registry: capability catalog is issued in the future")
	}
	if !now.Before(expires) {
		return CapCatalog{}, st, ErrCapExpired
	}
	sum := sha256.Sum256(b)
	digest := hex.EncodeToString(sum[:])
	if c.Serial < st.LastSerial || (c.Serial == st.LastSerial && st.LastSHA256 != "" && st.LastSHA256 != digest) {
		return CapCatalog{}, st, ErrCapRollback
	}
	if c.IndexSerial < indexSerial {
		return CapCatalog{}, st, ErrCapOlderThanIndex
	}
	return c, CapState{LastSerial: c.Serial, LastSHA256: digest}, nil
}

func (r *Registry) capLiveLocked() *CapCatalog {
	if r.capCat == nil || !r.o.Now().Before(r.capExpires) {
		return nil
	}
	return r.capCat
}

func (r *Registry) capEntryLocked(key string) (CapEntry, bool) {
	c := r.capLiveLocked()
	if c == nil {
		return CapEntry{}, false
	}
	for _, e := range c.Capabilities {
		if e.Capability == key {
			return e, true
		}
	}
	return CapEntry{}, false
}

// Contract returns the catalog's contract for key at minor and its hash.
func (r *Registry) Contract(key string, minor int) (capability.Contract, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.capEntryLocked(key)
	if !ok {
		return capability.Contract{}, "", false
	}
	for _, m := range e.Minors {
		if m.Minor == minor {
			return m.Contract, m.SHA256, true
		}
	}
	return capability.Contract{}, "", false
}

// DefaultProvider returns the catalog's default provider for key; verified means the signed index lists it and does not revoke it wholesale.
func (r *Registry) DefaultProvider(key string) (id string, verified, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.capEntryLocked(key)
	if !ok {
		return "", false, false
	}
	return e.DefaultProvider, r.verifiedInIndexLocked(e.DefaultProvider), true
}

func (r *Registry) verifiedInIndexLocked(id string) bool {
	p := r.findPlugin(id)
	if p == nil || r.stale() {
		return false
	}
	for _, v := range p.Versions {
		if _, rev := r.revocationLocked(id, v.Version); !rev {
			return true
		}
	}
	return false
}

// Providers lists the catalog's known providers of key.
func (r *Registry) Providers(key string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.capEntryLocked(key)
	if !ok {
		return nil
	}
	return slices.Clone(e.Providers)
}

// CatalogError is the last reason a fetched capability catalog was rejected, or empty.
func (r *Registry) CatalogError() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capErr
}

var _ capability.Catalog = (*Registry)(nil)
