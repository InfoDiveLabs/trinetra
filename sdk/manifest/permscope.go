package manifest

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// PermScope is what a manifest asks for, and a grant covers, within one permission; Targets are the admin's own choice.
type PermScope struct {
	Verbs      []string `json:"verbs,omitempty"`
	Flags      []string `json:"flags,omitempty"`
	Names      []string `json:"names,omitempty"`
	Unattended bool     `json:"unattended,omitempty"`
	Targets    []string `json:"targets,omitempty"`
}

// AllowsVerb reports whether v is one of the scope's verbs.
func (s PermScope) AllowsVerb(v string) bool { return v != "" && slices.Contains(s.Verbs, v) }

// HasFlag reports whether f is one of the scope's flags.
func (s PermScope) HasFlag(f string) bool { return f != "" && slices.Contains(s.Flags, f) }

func (s PermScope) manifestPart() PermScope {
	return PermScope{Verbs: slices.Clone(s.Verbs), Flags: slices.Clone(s.Flags), Names: slices.Clone(s.Names), Unattended: s.Unattended}
}

var (
	unitNamePattern    = regexp.MustCompile(`^[A-Za-z0-9_@][A-Za-z0-9:_.@-]{0,199}\*?$`)
	commandNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

	targetPatterns = map[string]*regexp.Regexp{
		"containers": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\*?$`),
		"projects":   regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}\*?$`),
		"guests":     regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,63}\*?$`),
		"units":      regexp.MustCompile(`^[A-Za-z0-9_@][A-Za-z0-9:_.@\\-]{0,199}\.(service|timer)$`),
		"processes":  regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,14}$`),
	}
)

var targetRules = map[string]string{
	"containers": "letters, digits, _ . -, up to 128, optional trailing *",
	"projects":   "lowercase letters, digits, _ -, up to 64, optional trailing *",
	"guests":     "letters, digits, _ . + -, up to 64, optional trailing *",
	"units":      "a unit name ending in .service or .timer, not starting with -",
	"processes":  "letters, digits, _ . + -, up to 15, not starting with -",
	"folders":    "absolute clean path, printable ASCII without spaces or * ? [ \\, at least two segments, up to 200 bytes",
}

const maxCertPatterns = 8

type nameLimit struct {
	max int
	re  *regexp.Regexp
	ok  func(string) error
}

var nameLimits = map[NameRule]nameLimit{
	NamesUnits:        {max: 16, re: unitNamePattern},
	NamesCommands:     {max: 32, re: commandNamePattern},
	NamesCertPatterns: {max: maxCertPatterns, ok: ValidCertPattern},
}

// ValidCertPattern is ValidLogPattern, except that the last directory segment may be exactly "*".
func ValidCertPattern(p string) error {
	if err := validPattern(p, true); err != nil {
		return errors.New(strings.Replace(err.Error(), "log pattern", "cert pattern", 1))
	}
	return nil
}

func (m Manifest) validatePermScopes() error {
	for _, p := range m.Permissions {
		in := InfoOf(p)
		if _, ok := m.PermScopes[p]; !ok && (len(in.Verbs) > 0 || in.Names != NamesNone) {
			return fmt.Errorf("manifest: scope: %s needs a scope entry", p)
		}
	}
	keys := make([]string, 0, len(m.PermScopes))
	for p := range m.PermScopes {
		keys = append(keys, string(p))
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := Permission(k)
		if !containsPerm(m.Permissions, p) {
			return fmt.Errorf("manifest: scope: %s is not a declared permission", p)
		}
		if err := validPermScope(p, m.PermScopes[p]); err != nil {
			return fmt.Errorf("manifest: scope: %w", err)
		}
		if p == PermProcRead || p == PermSystemdRead {
			return fmt.Errorf("manifest: scope: %s takes no scope in this release", p)
		}
	}
	return nil
}

func validPermScope(p Permission, s PermScope) error {
	in := InfoOf(p)
	if len(in.Verbs) == 0 && len(in.Flags) == 0 && in.Names == NamesNone && in.Mode != ModeInteractiveOrUnattended {
		return fmt.Errorf("%s takes no scope", p)
	}
	if len(s.Targets) > 0 {
		return fmt.Errorf("%s: targets are chosen by the admin, not the manifest", p)
	}
	if s.Unattended && in.Mode != ModeInteractiveOrUnattended {
		return fmt.Errorf("%s: unattended is not allowed", p)
	}
	if len(in.Verbs) > 0 && len(s.Verbs) == 0 {
		return fmt.Errorf("%s needs at least one verb", p)
	}
	if err := subsetOf(p, "verb", s.Verbs, in.Verbs); err != nil {
		return err
	}
	if err := subsetOf(p, "flag", s.Flags, in.Flags); err != nil {
		return err
	}
	return validNames(p, in.Names, s)
}

func subsetOf(p Permission, what string, got, allowed []string) error {
	for i, v := range got {
		switch {
		case !slices.Contains(allowed, v):
			return fmt.Errorf("%s: unknown %s %.40q", p, what, v)
		case slices.Contains(got[:i], v):
			return fmt.Errorf("%s: duplicate %s %q", p, what, v)
		}
	}
	return nil
}

func validNames(p Permission, rule NameRule, s PermScope) error {
	if rule == NamesNone {
		if len(s.Names) > 0 {
			return fmt.Errorf("%s takes no names", p)
		}
		return nil
	}
	lim := nameLimits[rule]
	if len(s.Names) == 0 && !(p == PermLogsJournal && s.HasFlag("kernel")) {
		return fmt.Errorf("%s needs at least one name", p)
	}
	if len(s.Names) > lim.max {
		return fmt.Errorf("%s has %d names; at most %d", p, len(s.Names), lim.max)
	}
	for i, n := range s.Names {
		if slices.Contains(s.Names[:i], n) {
			return fmt.Errorf("%s: duplicate name %.40q", p, n)
		}
		if lim.ok != nil {
			if err := lim.ok(n); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		} else if !lim.re.MatchString(n) {
			return fmt.Errorf("%s: name %.40q is invalid", p, n)
		}
	}
	return nil
}

func hasSelector(in PermInfo, s string) bool { return slices.Contains(in.Selectors, s) }

// ValidTargets checks admin-picked targets for p; an empty list is valid and matches nothing.
func ValidTargets(p Permission, ts []string) error {
	in := InfoOf(p)
	if len(ts) == 0 {
		return nil
	}
	if in.Targets == "" {
		return fmt.Errorf("%s takes no targets", p)
	}
	if len(ts) > in.MaxTargets {
		return fmt.Errorf("%s: at most %d targets", p, in.MaxTargets)
	}
	for i, t := range ts {
		if slices.Contains(ts[:i], t) {
			return fmt.Errorf("%s: duplicate target %.40q", p, t)
		}
		if err := validTarget(p, in, t, len(ts) == 1); err != nil {
			return err
		}
	}
	return nil
}

func validTarget(p Permission, in PermInfo, t string, alone bool) error {
	switch t {
	case "all", "label":
		if !hasSelector(in, t) {
			return fmt.Errorf("%s: target %q is not allowed for %s", p, t, in.Targets)
		}
		if t == "all" && !alone {
			return fmt.Errorf("%s: all must stand alone", p)
		}
		return nil
	}
	if in.Targets == "folders" {
		return validFolder(p, t)
	}
	if strings.HasSuffix(t, "*") && !hasSelector(in, "prefix") {
		return fmt.Errorf("%s: prefix targets are not allowed for %s", p, in.Targets)
	}
	if re := targetPatterns[in.Targets]; re == nil || !re.MatchString(t) {
		return fmt.Errorf("%s: target %.40q is invalid (%s: %s)", p, t, in.Targets, targetRules[in.Targets])
	}
	return nil
}

func validFolder(p Permission, t string) error {
	if !strings.HasPrefix(t, "/") {
		return fmt.Errorf("%s: folder %.40q must be an absolute path", p, t)
	}
	for i := 0; i < len(t); i++ {
		if t[i] < 0x21 || t[i] > 0x7e || strings.IndexByte(`*?[\`, t[i]) >= 0 {
			return fmt.Errorf("%s: target %.40q is invalid (folders: %s)", p, SanitizePrintable(t), targetRules["folders"])
		}
	}
	switch {
	case len(t) > maxLogPatternLen:
		return fmt.Errorf("%s: folder is longer than %d bytes", p, maxLogPatternLen)
	case filepath.Clean(t) != t:
		return fmt.Errorf("%s: folder %.40q must be clean", p, t)
	case strings.Count(t, "/") < 2:
		return fmt.Errorf("%s: folder %.40q needs at least two segments", p, t)
	}
	return nil
}

// TargetMatch reports whether name is covered by granted; labelled says the object carries the plugin-control label.
func TargetMatch(granted []string, name string, labelled bool) bool {
	for _, g := range granted {
		switch {
		case g == "all":
			return true
		case g == "label":
			if labelled {
				return true
			}
		case len(g) > 1 && strings.HasSuffix(g, "*"):
			if strings.HasPrefix(name, g[:len(g)-1]) {
				return true
			}
		case g != "" && g == name:
			return true
		}
	}
	return false
}

// TargetsOf returns the admin-picked targets of each permission in s.
func TargetsOf(s Scope) map[Permission][]string {
	var out map[Permission][]string
	for p, ps := range s.Perms {
		if len(ps.Targets) > 0 {
			if out == nil {
				out = map[Permission][]string{}
			}
			out[p] = ps.Targets
		}
	}
	return out
}

// CheckTargets reports whether every key of ts is one of perms, takes targets, and holds valid ones.
func CheckTargets(perms []Permission, ts map[Permission][]string) error {
	for p, list := range ts {
		if !slices.Contains(perms, p) || InfoOf(p).Targets == "" {
			return fmt.Errorf("targets given for %s, which is not requested or takes no targets", p)
		}
		if err := ValidTargets(p, list); err != nil {
			return err
		}
	}
	return nil
}

// WithTargets returns s with the targets of each key of ts replaced; an empty list clears them and adds no entry.
func (s Scope) WithTargets(ts map[Permission][]string) Scope {
	perms := maps.Clone(s.Perms)
	for p, list := range ts {
		ps, ok := perms[p]
		if !ok && len(list) == 0 {
			continue
		}
		if perms == nil {
			perms = map[Permission]PermScope{}
		}
		ps.Targets = nil
		if len(list) > 0 {
			ps.Targets = slices.Clone(list)
		}
		perms[p] = ps
	}
	s.Perms = perms
	return s
}

// PermDetails lists the scope detail lines a consent screen shows for one permission's scope, as given; ScopeDetails first drops what the permission does not have.
func PermDetails(s PermScope) []string {
	var d []string
	if len(s.Verbs) > 0 {
		d = append(d, "verbs: "+strings.Join(s.Verbs, ", "))
	}
	if len(s.Flags) > 0 {
		d = append(d, "flags: "+strings.Join(s.Flags, ", "))
	}
	d = append(d, s.Names...)
	if s.Unattended {
		d = append(d, "unattended: can act on its own, without anyone asking")
	}
	return d
}

// ScopeDetails lists the scope detail lines a consent screen shows for permission p within sc.
func ScopeDetails(sc Scope, p Permission) []string {
	var d []string
	switch p {
	case PermLogsFiles:
		d = slices.Clone(sc.LogFiles)
	case PermResourcesRaise:
		if r := sc.Resources; r != nil {
			if r.Memory != "" {
				d = append(d, fmt.Sprintf("memory %s (default %s)", r.Memory, DefaultResources.Memory))
			}
			if r.CPU != "" {
				d = append(d, fmt.Sprintf("cpu %s (default %s)", r.CPU, DefaultResources.CPU))
			}
			if r.Tasks != 0 {
				d = append(d, fmt.Sprintf("tasks %d (default %d)", r.Tasks, DefaultResources.Tasks))
			}
		}
	}
	if ps, ok := sc.Perms[p]; ok {
		d = append(d, PermDetails(vocabScope(p, ps))...)
	}
	return d
}

// vocabScope keeps only the verbs, flags, names and unattended mark of s that p's vocabulary allows.
func vocabScope(p Permission, s PermScope) PermScope {
	in := InfoOf(p)
	out := PermScope{Verbs: known(s.Verbs, in.Verbs), Flags: known(s.Flags, in.Flags), Unattended: s.Unattended && in.Mode == ModeInteractiveOrUnattended}
	if lim, ok := nameLimits[in.Names]; ok {
		for _, n := range s.Names {
			if slices.Contains(out.Names, n) || len(out.Names) == lim.max {
				continue
			}
			if lim.ok != nil && lim.ok(n) == nil || lim.ok == nil && lim.re.MatchString(n) {
				out.Names = append(out.Names, n)
			}
		}
	}
	return out
}
