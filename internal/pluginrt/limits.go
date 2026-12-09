package pluginrt

import (
	"errors"
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/hostlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// HostPolicy is the admin's bounds on what a plugin may be granted.
type HostPolicy struct {
	Ceiling  Limits
	LogRoots []string
	// ProtectedDirs are the daemon's own state, library and host directories; a log root may not overlap them.
	ProtectedDirs []string
}

// DefaultHostPolicy applies when the admin configured nothing.
var DefaultHostPolicy = HostPolicy{
	Ceiling:  Limits{MemoryMax: manifest.DefaultCeiling.Memory, CPUQuota: manifest.DefaultCeiling.CPU, TasksMax: manifest.DefaultCeiling.Tasks},
	LogRoots: []string{manifest.DefaultLogRoot},
}

// ErrHostPolicy matches errors that say this host's policy refuses a plugin's scope.
var ErrHostPolicy = errors.New("refused by host policy")

// PolicyError is a refusal by host policy; its text names the config key to change.
type PolicyError struct{ Msg string }

func (e *PolicyError) Error() string { return e.Msg }

// Is reports whether target is ErrHostPolicy.
func (e *PolicyError) Is(target error) bool { return target == ErrHostPolicy }

// PolicyReasonPrefix starts the Reason of a plugin that did not start because of host policy; StartEnabled retries such plugins.
const PolicyReasonPrefix = "not started by host policy: "

// CheckHostPolicy refuses a scope that exceeds the ceilings of p; a ceiling left empty is the default.
func CheckHostPolicy(s manifest.Scope, p HostPolicy) error {
	roots := p.LogRoots
	if len(roots) == 0 {
		roots = DefaultHostPolicy.LogRoots
	}
	for _, pat := range s.LogFiles {
		for _, root := range roots {
			for _, d := range p.ProtectedDirs {
				if d != "" && (within(root, d) || within(d, root)) {
					return &PolicyError{Msg: fmt.Sprintf("plugins.log_roots entry %s overlaps %s, which Trinetra itself uses", root, d)}
				}
			}
		}
		if err := hostlog.PatternAllowed(pat, roots); err != nil {
			return &PolicyError{Msg: err.Error()}
		}
	}
	r := s.Resources
	if r == nil {
		return nil
	}
	c := p.Ceiling
	if c.MemoryMax == "" {
		c.MemoryMax = DefaultHostPolicy.Ceiling.MemoryMax
	}
	if c.CPUQuota == "" {
		c.CPUQuota = DefaultHostPolicy.Ceiling.CPUQuota
	}
	if c.TasksMax == 0 {
		c.TasksMax = DefaultHostPolicy.Ceiling.TasksMax
	}
	mem, cpu, tasks, err := r.Numbers()
	if err != nil {
		return &PolicyError{Msg: fmt.Sprintf("plugin resources are invalid: %v", err)}
	}
	cm, err1 := manifest.ParseMemoryMiB(c.MemoryMax)
	cc, err2 := manifest.ParseCPUPercent(c.CPUQuota)
	if err1 != nil || err2 != nil {
		return &PolicyError{Msg: "this host's plugin limit ceilings are invalid"}
	}
	switch {
	case mem > cm:
		return &PolicyError{Msg: fmt.Sprintf("plugin wants memory %s; this host allows at most %s (plugins.max_memory)", r.Memory, c.MemoryMax)}
	case cpu > cc:
		return &PolicyError{Msg: fmt.Sprintf("plugin wants cpu %s; this host allows at most %s (plugins.max_cpu)", r.CPU, c.CPUQuota)}
	case tasks > c.TasksMax:
		return &PolicyError{Msg: fmt.Sprintf("plugin wants tasks %d; this host allows at most %d (plugins.max_tasks)", r.Tasks, c.TasksMax)}
	}
	return nil
}

// EffectiveLimits is DefaultLimits overlaid with the granted resources when resources.raise is granted.
func EffectiveLimits(granted []manifest.Permission, s manifest.Scope) Limits {
	lim := DefaultLimits
	if s.Resources == nil || !containsPermission(granted, manifest.PermResourcesRaise) {
		return lim
	}
	if s.Resources.Memory != "" {
		lim.MemoryMax = s.Resources.Memory
	}
	if s.Resources.CPU != "" {
		lim.CPUQuota = s.Resources.CPU
	}
	if s.Resources.Tasks != 0 {
		lim.TasksMax = s.Resources.Tasks
	}
	return lim
}

func containsPermission(list []manifest.Permission, p manifest.Permission) bool {
	for _, q := range list {
		if q == p {
			return true
		}
	}
	return false
}

// grantedScope is the scope of mf that perms cover.
func grantedScope(perms []manifest.Permission, mf manifest.Manifest) manifest.Scope {
	m := mf
	m.Permissions = nil
	for _, p := range mf.Permissions {
		if containsPermission(perms, p) {
			m.Permissions = append(m.Permissions, p)
		}
	}
	return m.Scope()
}

func within(dir, path string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }
