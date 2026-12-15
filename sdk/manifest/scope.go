package manifest

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Resources is a resources.raise request; an empty field stays at the default.
type Resources struct {
	Memory string `json:"memory,omitempty"`
	CPU    string `json:"cpu,omitempty"`
	Tasks  int    `json:"tasks,omitempty"`
}

// DefaultResources are the limits every plugin runs under.
var DefaultResources = Resources{Memory: "256M", CPU: "50%", Tasks: 64}

// DefaultCeiling is the largest request a default host accepts.
var DefaultCeiling = Resources{Memory: "1G", CPU: "200%", Tasks: 512}

// DefaultLogRoot is the directory log_files patterns must sit in on a default host.
const DefaultLogRoot = "/var/log"

const (
	maxLogPatterns   = 8
	maxLogPatternLen = 200
	maxMemoryMiB     = 1 << 20
	maxCPUPercent    = 1 << 16
	maxTasks         = 1 << 20
)

// Scope is what a grant covers beyond the permission names.
type Scope struct {
	LogFiles  []string                 `json:"log_files,omitempty"`
	Resources *Resources               `json:"resources,omitempty"`
	Perms     map[Permission]PermScope `json:"perms,omitempty"`
}

// Scope returns the scope m declares; a field counts only while its permission is declared.
func (m Manifest) Scope() Scope {
	var s Scope
	if containsPerm(m.Permissions, PermLogsFiles) && len(m.LogFiles) > 0 {
		s.LogFiles = slices.Clone(m.LogFiles)
	}
	if containsPerm(m.Permissions, PermResourcesRaise) && m.Resources != nil {
		r := *m.Resources
		s.Resources = &r
	}
	for p, ps := range m.PermScopes {
		if containsPerm(m.Permissions, p) {
			if s.Perms == nil {
				s.Perms = map[Permission]PermScope{}
			}
			s.Perms[p] = ps.manifestPart()
		}
	}
	return s
}

// parseCanonical parses plain decimal digits with no leading zero, sign or space.
func parseCanonical(s string) (uint64, error) {
	if s == "" || len(s) > 10 || s[0] == '0' {
		return 0, errors.New("not a canonical number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("not a canonical number")
		}
	}
	return strconv.ParseUint(s, 10, 32)
}

// ParseMemoryMiB parses "<n>M" or "<n>G" into mebibytes.
func ParseMemoryMiB(s string) (int, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("memory %q: want an integer with M or G, such as 512M", s)
	}
	mult := 0
	switch s[len(s)-1] {
	case 'M':
		mult = 1
	case 'G':
		mult = 1024
	default:
		return 0, fmt.Errorf("memory %q: want an integer with M or G, such as 512M", s)
	}
	n, err := parseCanonical(s[:len(s)-1])
	if err != nil || n == 0 || n*uint64(mult) > maxMemoryMiB {
		return 0, fmt.Errorf("memory %q: want an integer with M or G, such as 512M", s)
	}
	return int(n) * mult, nil
}

// ParseCPUPercent parses "<n>%" where 100% is one core.
func ParseCPUPercent(s string) (int, error) {
	n, err := parseCanonical(strings.TrimSuffix(s, "%"))
	if !strings.HasSuffix(s, "%") || err != nil || n == 0 || n > maxCPUPercent {
		return 0, fmt.Errorf("cpu %q: want an integer percentage such as 200%%", s)
	}
	return int(n), nil
}

type resourceNums struct{ mem, cpu, tasks int }

func (r Resources) nums() (resourceNums, error) {
	n := resourceNums{}
	var err error
	if r.Memory != "" {
		if n.mem, err = ParseMemoryMiB(r.Memory); err != nil {
			return n, err
		}
	}
	if r.CPU != "" {
		if n.cpu, err = ParseCPUPercent(r.CPU); err != nil {
			return n, err
		}
	}
	if r.Tasks != 0 {
		if r.Tasks < 0 || r.Tasks > maxTasks {
			return n, fmt.Errorf("tasks %d: want a positive integer", r.Tasks)
		}
		n.tasks = r.Tasks
	}
	return n, nil
}

// Numbers returns the stated values as MiB, percent and tasks; a field left out is 0.
func (r Resources) Numbers() (memMiB, cpuPct, tasks int, err error) {
	n, err := r.nums()
	return n.mem, n.cpu, n.tasks, err
}

// Validate checks the shape of a resources request.
func (r Resources) Validate() error {
	n, err := r.nums()
	if err != nil {
		return err
	}
	d, _ := DefaultResources.nums()
	raises := false
	for _, c := range []struct {
		name      string
		val, def  int
		def2, set string
		stated    bool
	}{
		{"memory", n.mem, d.mem, DefaultResources.Memory, r.Memory, r.Memory != ""},
		{"cpu", n.cpu, d.cpu, DefaultResources.CPU, r.CPU, r.CPU != ""},
		{"tasks", n.tasks, d.tasks, strconv.Itoa(DefaultResources.Tasks), strconv.Itoa(r.Tasks), r.Tasks != 0},
	} {
		if !c.stated {
			continue
		}
		if c.val < c.def {
			return fmt.Errorf("%s %s is below the default %s", c.name, c.set, c.def2)
		}
		raises = raises || c.val > c.def
	}
	if !raises {
		return errors.New("resources must raise at least one limit above the default")
	}
	return nil
}

// ValidLogPattern applies the shape rules of a log_files pattern.
func ValidLogPattern(p string) error { return validPattern(p, false) }

func validPattern(p string, wildLastDir bool) error {
	if len(p) > maxLogPatternLen {
		return fmt.Errorf("log pattern %.40q...: at most %d bytes", p, maxLogPatternLen)
	}
	if strings.IndexByte(p, 0) >= 0 {
		return errors.New("log pattern contains a NUL byte")
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x21 || p[i] > 0x7e {
			return fmt.Errorf("log pattern %q: only printable ASCII without spaces is allowed", SanitizePrintable(p))
		}
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("log pattern %q must be an absolute path", p)
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return fmt.Errorf("log pattern %q must not contain ..", p)
	}
	if filepath.Clean(p) != p {
		return fmt.Errorf("log pattern %q must be clean (no //, ./ or trailing /)", p)
	}
	dir, base := filepath.Split(p)
	if base == "" {
		return fmt.Errorf("log pattern %q needs a file name", p)
	}
	if wildLastDir && strings.HasSuffix(dir, "/*/") {
		dir = strings.TrimSuffix(dir, "*/")
	}
	if strings.ContainsAny(dir, `*?[\`) {
		return fmt.Errorf("log pattern %q: the directory part must be literal (no * ? [ or \\)", p)
	}
	if strings.ContainsAny(base, `?[\`) {
		return fmt.Errorf("log pattern %q: the file name may use only * as a wildcard; [ ? or \\ are not allowed", p)
	}
	if len(strings.ReplaceAll(base, "*", "")) < 3 {
		return fmt.Errorf("log pattern %q: the file name needs at least 3 literal characters", p)
	}
	return nil
}

func (m Manifest) validateScope() error {
	has := func(p Permission) bool { return containsPerm(m.Permissions, p) }
	switch {
	case len(m.LogFiles) > 0 && !has(PermLogsFiles):
		return fmt.Errorf("manifest: log_files needs the %s permission", PermLogsFiles)
	case len(m.LogFiles) == 0 && has(PermLogsFiles):
		return fmt.Errorf("manifest: %s needs at least one log_files pattern", PermLogsFiles)
	case m.Resources != nil && !has(PermResourcesRaise):
		return fmt.Errorf("manifest: resources needs the %s permission", PermResourcesRaise)
	case m.Resources == nil && has(PermResourcesRaise):
		return fmt.Errorf("manifest: %s needs a resources request", PermResourcesRaise)
	}
	if len(m.LogFiles) > maxLogPatterns {
		return fmt.Errorf("manifest: log_files has %d patterns; at most %d", len(m.LogFiles), maxLogPatterns)
	}
	seen := map[string]bool{}
	for _, p := range m.LogFiles {
		if err := ValidLogPattern(p); err != nil {
			return fmt.Errorf("manifest: log_files: %w", err)
		}
		if seen[p] {
			return fmt.Errorf("manifest: log_files: duplicate %q", p)
		}
		seen[p] = true
	}
	if m.Resources != nil {
		if err := m.Resources.Validate(); err != nil {
			return fmt.Errorf("manifest: %w", err)
		}
	}
	return m.validatePermScopes()
}

// SanitizePrintable replaces every byte outside printable ASCII with '?'.
func SanitizePrintable(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}
