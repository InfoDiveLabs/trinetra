package capability

import (
	"encoding/json"
	"fmt"
)

// The limits the signed capability catalog is built and accepted under.
const (
	MaxCapCatalogBytes = 4 << 20
	MaxCapEntries      = 256
	MaxCapProviders    = 64
	MaxCapMinors       = 64
)

// VerifyMinor requires c to survive the JSON round trip the catalog applies and to hash to sha.
func VerifyMinor(c Contract, sha string) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := ParseContract(raw); err != nil {
		return err
	}
	if got := c.Hash(); got != sha {
		return fmt.Errorf("sha256 %s does not match the contract's hash %s", sha, got)
	}
	return nil
}

// CheckEntries applies the limits of the signed catalog to entries read from a tree: counts, the contract round trip and the encoded size.
func CheckEntries(ents []Entry) error {
	if len(ents) > MaxCapEntries {
		return fmt.Errorf("capability catalog lists more than %d capabilities", MaxCapEntries)
	}
	type minorDoc struct {
		Minor    int      `json:"minor"`
		SHA256   string   `json:"sha256"`
		Contract Contract `json:"contract"`
	}
	type entryDoc struct {
		Capability      string     `json:"capability"`
		DefaultProvider string     `json:"default_provider"`
		Providers       []string   `json:"providers"`
		Minors          []minorDoc `json:"minors"`
	}
	size := 256
	for _, e := range ents {
		if len(e.Providers) == 0 || len(e.Providers) > MaxCapProviders {
			return fmt.Errorf("capability catalog: %s: needs between 1 and %d providers", e.Capability, MaxCapProviders)
		}
		if len(e.Minors) == 0 || len(e.Minors) > MaxCapMinors {
			return fmt.Errorf("capability catalog: %s: needs between 1 and %d contract minors", e.Capability, MaxCapMinors)
		}
		doc := entryDoc{e.Capability, e.DefaultProvider, e.Providers, make([]minorDoc, len(e.Minors))}
		for i, m := range e.Minors {
			if err := VerifyMinor(m.Contract, m.SHA256); err != nil {
				return fmt.Errorf("capability catalog: %s: minor %d: %w", e.Capability, m.Minor, err)
			}
			doc.Minors[i] = minorDoc{m.Minor, m.SHA256, m.Contract}
		}
		b, err := json.MarshalIndent(doc, "    ", "  ")
		if err != nil {
			return err
		}
		size += len(b) + 6
	}
	if size > MaxCapCatalogBytes {
		return fmt.Errorf("capability catalog larger than %d bytes", MaxCapCatalogBytes)
	}
	return nil
}
