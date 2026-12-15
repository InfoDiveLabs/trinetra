// Package plugincheck is the one plugin validator: the host runs ModeHost at install, authors run ModeAuthor, the registry runs ModeRegistry.
package plugincheck

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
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

// Finding is one rule violation; a Note is advice that fails no mode.
type Finding struct {
	Rule string
	Msg  string
	Warn bool
	Note bool
}

func (f Finding) String() string { return f.Rule + ": " + f.Msg }

// Errors returns the findings that fail mode; in ModeRegistry that is every finding.
func Errors(fs []Finding, mode Mode) []Finding {
	var out []Finding
	for _, f := range fs {
		if !f.Note && (!f.Warn || mode == ModeRegistry) {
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
	if _, err := semver.Parse(m.Version); err != nil {
		add("semver", "version %q is not semver: %v", m.Version, err)
	}
	if _, _, err := manifest.ParseHostAPI(m.HostAPI); err != nil {
		add("host_api", "%v", err)
	}
	if m.ConfigSchema != nil {
		for _, name := range slices.Sorted(maps.Keys(m.ConfigSchema.Properties)) {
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
		fs = append(fs, providerUnattended(m)...)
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

// SourceFunc scans the plugin source in dir against its manifest, contracts and catalog.
type SourceFunc func(dir string, m manifest.Manifest, contracts map[string]capability.Contract, cat capability.Catalog) ([]Finding, error)

// Options carries what Lint and Dir compare a plugin against; a nil Source, Imports or Outside skips those rules.
type Options struct {
	Registry  string             // registry root; "" finds it by walking up to the directory holding .sdk-tool-version
	Catalog   capability.Catalog // nil reads <Registry>/capabilities when a registry is found
	Source    SourceFunc
	Imports   ImportsFunc
	Outside   OutsideFunc
	Static    bool   // manifest, lint, capabilities, ownership, imports and embedded manifest only; applies no module rules, inherits the caller's environment and is not a gate for untrusted directories
	SDKDir    string // local SDK checkout; overlays it and skips module-sum
	Base      string // commit from ResolveBase; "" skips the bump rule
	Out       string // keep the build under Out/<id>/ (plugin.json with hashes, bin/linux-<arch>/, files/, contracts/)
	BuildOnly bool   // build and hash the matrix from the pristine copy; run no embedded manifest, vet or test

	Stdout, Stderr io.Writer
}

// Lint lints the plugin source tree at dir, comparing its capabilities with o.Catalog when set.
func Lint(dir string, mode Mode, o Options) ([]Finding, error) {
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
	if o.Source != nil {
		src, err := o.Source(dir, m, contracts, o.Catalog)
		if err != nil {
			return nil, err
		}
		for _, f := range src {
			if mode != ModeHost || f.Rule == "method-api" {
				fs = append(fs, f)
			}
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

func providerUnattended(m manifest.Manifest) []Finding {
	if len(m.Provides) == 0 {
		return nil
	}
	var fs []Finding
	for _, p := range m.Permissions {
		if ps, ok := m.PermScopes[p]; ok && ps.Unattended && manifest.InfoOf(p).Ticketed() {
			fs = append(fs, Finding{Rule: "provider-unattended", Warn: true, Note: true,
				Msg: fmt.Sprintf("provides %s and holds %s unattended: a plugin that uses %s can make this plugin act without an admin's click", strings.Join(m.Provides, ", "), p, strings.Join(m.Provides, " or "))})
		}
	}
	return fs
}

func splitNotes(fs []Finding) (kept []Finding, notes []string) {
	for _, f := range fs {
		if f.Note {
			notes = append(notes, f.String())
		} else {
			kept = append(kept, f)
		}
	}
	return kept, notes
}
