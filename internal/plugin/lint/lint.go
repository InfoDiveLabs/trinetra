// Package lint is the one plugin validator: the host runs ModeHost at install, authors run ModeAuthor, the registry runs ModeRegistry.
package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Mode picks the rule set.
type Mode int

const (
	// ModeHost holds the hard rules the host enforces at install.
	ModeHost Mode = iota
	// ModeAuthor adds the permission scan, whose unused findings are warnings.
	ModeAuthor
	// ModeRegistry adds listing rules and treats every finding as an error.
	ModeRegistry
)

// Finding is one rule violation.
type Finding struct {
	Rule string
	Msg  string
	Warn bool
}

func (f Finding) String() string { return f.Rule + ": " + f.Msg }

// Errors returns the findings that fail mode; in ModeRegistry that is every finding.
func Errors(fs []Finding, mode Mode) []Finding {
	var out []Finding
	for _, f := range fs {
		if !f.Warn || mode == ModeRegistry {
			out = append(out, f)
		}
	}
	return out
}

var spdxLike = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+-]*( (AND|OR|WITH) [A-Za-z0-9][A-Za-z0-9.+-]*)*$`)

// Manifest applies the manifest rules of mode.
func Manifest(m manifest.Manifest, mode Mode) []Finding {
	var fs []Finding
	add := func(rule, format string, a ...any) {
		fs = append(fs, Finding{Rule: rule, Msg: fmt.Sprintf(format, a...)})
	}
	if !manifest.IDPattern.MatchString(m.ID) {
		add("id", "id %q must match %s", m.ID, manifest.IDPattern)
	}
	if _, err := update.ParseVersion(m.Version); err != nil {
		add("semver", "version %q is not semver: %v", m.Version, err)
	}
	if _, _, err := manifest.ParseHostAPI(m.HostAPI); err != nil {
		add("host_api", "%v", err)
	}
	if m.ConfigSchema != nil {
		for _, name := range sortedKeys(m.ConfigSchema.Properties) {
			p := m.ConfigSchema.Properties[name]
			if p == nil || strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Description) == "" {
				add("config-title", "config_schema property %q needs a title and a description", name)
			}
		}
	}
	capsAPI := manifest.CapsMinAPIError(m)
	permAPI := map[string]bool{}
	for _, err := range protocol.PermsMinAPIErrors(m) {
		permAPI[err.Error()] = true
		add("perm-api", "%v", err)
	}
	for _, err := range protocol.ManifestMinAPIErrors(m) {
		if (capsAPI == nil || err.Error() != capsAPI.Error()) && !permAPI[err.Error()] {
			add("channels-api", "%v", err)
		}
	}
	if mode != ModeHost {
		fs = append(fs, scopeFindings(m)...)
	}
	if mode != ModeRegistry {
		return fs
	}
	if strings.TrimSpace(m.Publisher) == "" {
		add("publisher", "publisher is required")
	}
	if d := strings.TrimSpace(m.Description); d == "" || utf8.RuneCountInString(m.Description) > 160 {
		add("description", "description must be 1-160 characters")
	}
	if !spdxLike.MatchString(m.License) {
		add("license", "license must be an SPDX identifier such as Apache-2.0")
	}
	if strings.TrimSpace(m.Homepage) == "" {
		add("source", "homepage must link to the plugin source")
	}
	for _, p := range m.Permissions {
		if strings.TrimSpace(m.PermissionReasons[p]) == "" {
			add("perm-reason", "permission %s needs an entry in permission_reasons", p)
		}
	}
	crit := 0
	for _, p := range m.Permissions {
		if manifest.InfoOf(p).Tier == manifest.TierCritical {
			crit++
		}
	}
	if len(m.Permissions) > 8 || crit >= 2 {
		fs = append(fs, Finding{Rule: "perm-count", Warn: true,
			Msg: fmt.Sprintf("%d permissions, %d critical; a plugin asking for more than 8, or for 2 or more critical ones, should be split", len(m.Permissions), crit)})
	}
	return fs
}

// Dir lints the plugin source tree at dir without a capability catalog.
func Dir(dir string, mode Mode) ([]Finding, error) { return DirWith(dir, mode, Options{}) }

// DirWith lints the plugin source tree at dir, comparing its capabilities with o.Catalog when set.
func DirWith(dir string, mode Mode, o Options) ([]Finding, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, err
	}
	m, err := manifest.DecodeSource(raw)
	if err != nil {
		return nil, err
	}
	contracts, _, err := capability.ReadDir(filepath.Join(dir, "contracts"))
	if err != nil {
		return nil, err
	}
	fs := Manifest(m, mode)
	fs = append(fs, Caps(m, contracts, o.Catalog, mode)...)
	src, err := source(dir, m, contracts, o.Catalog)
	if err != nil {
		return nil, err
	}
	for _, f := range src {
		if mode != ModeHost || f.Rule == "method-api" {
			fs = append(fs, f)
		}
	}
	if mode == ModeRegistry {
		rf, err := readmeFindings(dir, m)
		if err != nil {
			return nil, err
		}
		fs = append(fs, rf...)
	}
	return fs, nil
}
