package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// ScopeWidened returns the permissions whose scope next widens over granted; a value it cannot parse counts as wider.
func ScopeWidened(granted, next manifest.Scope) []manifest.Permission {
	var out []manifest.Permission
	for _, p := range next.LogFiles {
		if !slices.Contains(granted.LogFiles, p) {
			out = append(out, manifest.PermLogsFiles)
			break
		}
	}
	if next.Resources != nil && resourcesWidened(granted.Resources, *next.Resources) {
		out = append(out, manifest.PermResourcesRaise)
	}
	return append(out, widenedPerms(granted.Perms, next.Perms)...)
}

func resourcesWidened(granted *manifest.Resources, next manifest.Resources) bool {
	mem, cpu, tasks, err := next.Numbers()
	if err != nil {
		return true
	}
	gmem, gcpu, gtasks, _ := manifest.DefaultResources.Numbers()
	if granted != nil {
		m, c, t, err := granted.Numbers()
		if err != nil {
			return true
		}
		if m != 0 {
			gmem = m
		}
		if c != 0 {
			gcpu = c
		}
		if t != 0 {
			gtasks = t
		}
	}
	return mem > gmem || cpu > gcpu || tasks > gtasks
}

// ConsentLine is one permission as the consent screens show it.
type ConsentLine struct {
	Name    string
	Tier    string
	Desc    string
	Details []string
}

// HostBindGap, when set by the host, reports how far this host fails to stop a plugin without net.listen from receiving on ports: "all", "udp" (TCP listening is restricted) or "". Consent for net.outbound then says so. It changes descriptions only, never the consent digest.
var HostBindGap func() string

const (
	bindUnrestrictedNote = "; this host does not restrict listening, so the plugin may also receive connections on network ports"
	bindUDPOnlyNote      = "; this host restricts TCP listening only, so the plugin may also receive UDP traffic on a port it chooses"
	bindGapCacheTTL      = 30 * time.Second
)

// BindGapOfTierLine reads the bind gap off an isolation tier line: "all", "udp" or "".
func BindGapOfTierLine(line string) string {
	switch {
	case strings.Contains(line, "no bind restriction"), strings.HasPrefix(line, "none"):
		return "all"
	case strings.Contains(line, "no UDP bind restriction"):
		return "udp"
	}
	return ""
}

// BindGapFrom returns a HostBindGap that reads the daemon's isolation line from list, cached for 30 seconds; when the daemon cannot be asked it reports "all".
func BindGapFrom(list func() ([]Status, error)) func() string { return bindGapFrom(list, time.Now) }

func bindGapFrom(list func() ([]Status, error), now func() time.Time) func() string {
	var mu sync.Mutex
	var gap string
	var at time.Time
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if !at.IsZero() && now().Sub(at) < bindGapCacheTTL {
			return gap
		}
		sts, err := list()
		if err != nil {
			return "all"
		}
		for _, st := range sts {
			if st.Isolation != "" {
				gap, at = BindGapOfTierLine(st.Isolation), now()
				return gap
			}
		}
		return "all"
	}
}

// ConsentLines returns the line for each of perms, with m's scope as detail lines.
func ConsentLines(m manifest.Manifest, perms []manifest.Permission) []ConsentLine {
	sc := m.Scope()
	out := make([]ConsentLine, 0, len(perms))
	for _, p := range perms {
		l := ConsentLine{Name: string(p), Tier: manifest.InfoOf(p).Tier.String(), Desc: manifest.Describe(p)}
		if p == manifest.PermNetOutbound && HostBindGap != nil {
			switch HostBindGap() {
			case "all":
				l.Desc += bindUnrestrictedNote
			case "udp":
				l.Desc += bindUDPOnlyNote
			}
		}
		switch p {
		case manifest.PermLogsFiles:
			l.Details = slices.Clone(sc.LogFiles)
		case manifest.PermResourcesRaise:
			if r := sc.Resources; r != nil {
				if r.Memory != "" {
					l.Details = append(l.Details, fmt.Sprintf("memory %s (default %s)", r.Memory, manifest.DefaultResources.Memory))
				}
				if r.CPU != "" {
					l.Details = append(l.Details, fmt.Sprintf("cpu %s (default %s)", r.CPU, manifest.DefaultResources.CPU))
				}
				if r.Tasks != 0 {
					l.Details = append(l.Details, fmt.Sprintf("tasks %d (default %d)", r.Tasks, manifest.DefaultResources.Tasks))
				}
			}
		}
		if ps, ok := sc.Perms[p]; ok {
			l.Details = append(l.Details, permDetails(ps)...)
		}
		out = append(out, l)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ti, tj := manifest.InfoOf(manifest.Permission(out[i].Name)).Tier, manifest.InfoOf(manifest.Permission(out[j].Name)).Tier; ti != tj {
			return ti > tj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// HasConsentDetails reports whether consent for m shows any scope detail lines.
func HasConsentDetails(m manifest.Manifest) bool {
	for _, l := range ConsentLines(m, m.Permissions) {
		if len(l.Details) > 0 {
			return true
		}
	}
	return false
}

// ConsentDigest is the sha256 hex of the plugin id, version and package sha256, the permission names and scope details of m for perms, and its requires and provides; it excludes description text, and consent is bound to it.
func ConsentDigest(m manifest.Manifest, perms []manifest.Permission, packageSHA string) string {
	var caps []string
	for _, q := range m.Requires {
		r := "requires " + q.Capability
		if q.Optional {
			r += " optional"
		}
		caps = append(caps, r)
	}
	for _, p := range m.Provides {
		caps = append(caps, "provides "+p)
	}
	sort.Strings(caps)
	caps = append(caps, "package "+strings.ToLower(packageSHA))
	return digestLines(m.ID, m.Version, ConsentLines(m, perms), caps...)
}

func digestLines(id, version string, lines []ConsentLine, extra ...string) string {
	lines = slices.Clone(lines)
	sort.Slice(lines, func(i, j int) bool { return lines[i].Name < lines[j].Name })
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", id, version)
	for _, l := range lines {
		fmt.Fprintf(h, "%s\x00%s\x00", l.Name, strings.Join(l.Details, "\x01"))
	}
	for _, e := range extra {
		fmt.Fprintf(h, "\x02%s\x00", e)
	}
	return hex.EncodeToString(h.Sum(nil))
}
