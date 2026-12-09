package manifest

import (
	"fmt"
	"regexp"
	"strconv"
)

// MaxContractsPerPlugin bounds the capabilities one plugin may provide.
const MaxContractsPerPlugin = 8

// MaxRequiresPerPlugin bounds the capabilities one plugin may require.
const MaxRequiresPerPlugin = 16

var (
	// CapNamePattern is the shape of a capability name.
	CapNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	capRefPattern  = regexp.MustCompile(`^([a-z][a-z0-9-]{1,31})@([1-9][0-9]{0,5})(?:\.(0|[1-9][0-9]{0,5}))?$`)
)

// CapRef names a capability at a major version and, for a requirement, a minor floor.
type CapRef struct {
	Name         string
	Major, Minor int
}

// ParseCapRef parses "name@major" or "name@major.minor".
func ParseCapRef(s string) (CapRef, error) {
	m := capRefPattern.FindStringSubmatch(s)
	if m == nil {
		return CapRef{}, fmt.Errorf("capability %q: want name@major or name@major.minor", s)
	}
	major, _ := strconv.Atoi(m[2])
	minor := 0
	if m[3] != "" {
		minor, _ = strconv.Atoi(m[3])
	}
	return CapRef{Name: m[1], Major: major, Minor: minor}, nil
}

// ParseCapKey parses "name@major" and refuses a minor.
func ParseCapKey(s string) (CapRef, error) {
	r, err := ParseCapRef(s)
	if err != nil {
		return CapRef{}, err
	}
	if r.Key() != s {
		return CapRef{}, fmt.Errorf("capability %q: want name@major without a minor", s)
	}
	return r, nil
}

// Key is "name@major".
func (r CapRef) Key() string { return fmt.Sprintf("%s@%d", r.Name, r.Major) }

// String is "name@major.minor".
func (r CapRef) String() string { return fmt.Sprintf("%s@%d.%d", r.Name, r.Major, r.Minor) }

// Requirement is one capability a plugin consumes; Optional ones may stay unbound.
type Requirement struct {
	Capability string `json:"capability"`
	Optional   bool   `json:"optional,omitempty"`
}

func (m Manifest) validateCaps() error {
	if len(m.Provides) > MaxContractsPerPlugin {
		return fmt.Errorf("manifest: provides: at most %d capabilities", MaxContractsPerPlugin)
	}
	if len(m.Requires) > MaxRequiresPerPlugin {
		return fmt.Errorf("manifest: requires: at most %d capabilities", MaxRequiresPerPlugin)
	}
	provided := map[string]bool{}
	for _, p := range m.Provides {
		r, err := ParseCapKey(p)
		if err != nil {
			return fmt.Errorf("manifest: provides: %w", err)
		}
		if provided[r.Key()] {
			return fmt.Errorf("manifest: provides: duplicate %q", p)
		}
		provided[r.Key()] = true
	}
	required := map[string]bool{}
	for _, q := range m.Requires {
		r, err := ParseCapRef(q.Capability)
		if err != nil {
			return fmt.Errorf("manifest: requires: %w", err)
		}
		if provided[r.Key()] {
			return fmt.Errorf("manifest: requires: %s is provided by this plugin itself", r.Key())
		}
		if required[r.Key()] {
			return fmt.Errorf("manifest: requires: duplicate %s", r.Key())
		}
		required[r.Key()] = true
	}
	if len(m.Contracts) != len(provided) {
		return fmt.Errorf("manifest: contracts: keys must equal provides")
	}
	for k, h := range m.Contracts {
		if !provided[k] {
			return fmt.Errorf("manifest: contracts: %q is not in provides", k)
		}
		if !sha256Hex.MatchString(h) {
			return fmt.Errorf("manifest: contracts: hash for %s must be 64 lowercase hex characters", k)
		}
	}
	return nil
}

// CapsMinAPIError is non-nil when provides or requires are declared below host_api 1.2.
func CapsMinAPIError(m Manifest) error {
	if len(m.Provides) == 0 && len(m.Requires) == 0 {
		return nil
	}
	if maj, mn, err := HostAPIFloor(m.HostAPI); err != nil || maj < 1 || (maj == 1 && mn < 2) {
		return fmt.Errorf("manifest: provides/requires need host_api ^1.2; plugin declares %s", m.HostAPI)
	}
	return nil
}
