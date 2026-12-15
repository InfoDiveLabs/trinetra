package plugin

import (
	"slices"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// invalidPlacements stands for the placements of a manifest that fails validation; no valid manifest yields this line.
const invalidPlacements = "invalid"

// consentPlacements is what the consent digest covers: the placements of m, taken only from a manifest that validates.
func consentPlacements(m manifest.Manifest) []string {
	p := manifest.EffectivePlacements(m)
	if len(p) == 0 {
		return nil
	}
	if m.Validate() != nil {
		return []string{invalidPlacements}
	}
	return p
}

// PlacementsAdded returns the placements in next that granted lacks, sorted.
func PlacementsAdded(granted, next []string) []string {
	var out []string
	for _, l := range next {
		if !slices.Contains(granted, l) && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// PlacementGranted reports whether the placement line was consented to.
func (i Installed) PlacementGranted(line string) bool {
	return slices.Contains(i.ConsentedPlacements(), line)
}

// ConsentedPlacements are the placements the install may show. An install below host_api 1.5 with no recorded placements was consented to before placements were tracked there, so its installed manifest's own placements count as consented.
func (i Installed) ConsentedPlacements() []string {
	if i.GrantedPlacements == nil {
		if major, minor, err := manifest.HostAPIFloor(i.Manifest.HostAPI); err == nil && (major < 1 || major == 1 && minor < 5) {
			return manifest.EffectivePlacements(i.Manifest)
		}
	}
	return i.GrantedPlacements
}

type placementScreen struct {
	name  string
	kinds []string
}

var placementScreens = []placementScreen{
	{"Monitoring containers", []string{"action container", "column container"}},
	{"Container details", []string{"section container"}},
	{"Monitoring services", []string{"column service"}},
	{"Monitoring processes", []string{"column process"}},
	{"Fleet nodes", []string{"action node", "column node"}},
	{"Alerts", []string{"action alert", "column alert"}},
	{"Alert details", []string{"section alert"}},
	{"Errors", []string{"action error", "column error"}},
	{"Host page", []string{"section host"}},
	{"Dashboard", []string{"stat dashboard"}},
	{"Sidebar, under Monitor", []string{"nav monitor"}},
	{"Sidebar, under Settings", []string{"nav settings"}},
}

var placementNouns = map[string][2]string{
	"action":  {"button", "buttons"},
	"column":  {"column", "columns"},
	"section": {"section", "sections"},
	"stat":    {"tile", "tiles"},
}

// PlacementLabels lists where m appears on core screens, one host-written line per screen.
func PlacementLabels(m manifest.Manifest) []string { return placementLabels(m, nil) }

// PlacementLabelsFor is PlacementLabels limited to the given placement lines.
func PlacementLabelsFor(m manifest.Manifest, lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	return placementLabels(m, func(l string) bool { return slices.Contains(lines, l) })
}

func placementLabels(m manifest.Manifest, keep func(string) bool) []string {
	lines := manifest.EffectivePlacements(m)
	if len(lines) == 0 {
		return nil
	}
	type item struct {
		order, idx  int
		line, title string
	}
	titles := map[string][]item{}
	for i, s := range m.Contributes.Slots {
		single := manifest.Manifest{HostAPI: m.HostAPI, Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{s}}}
		p := manifest.EffectivePlacements(single)
		if len(p) != 1 || keep != nil && !keep(p[0]) {
			continue
		}
		f := strings.Fields(p[0])
		key := f[0] + " " + f[1]
		if slices.ContainsFunc(titles[key], func(x item) bool { return x.line == p[0] }) {
			continue
		}
		titles[key] = append(titles[key], item{s.SortOrder(), i, p[0], manifest.SanitizePrintable(s.Title)})
	}
	var out []string
	for _, sc := range placementScreens {
		var parts []string
		for _, k := range sc.kinds {
			its := titles[k]
			if len(its) == 0 {
				continue
			}
			sort.SliceStable(its, func(a, b int) bool {
				if its[a].order != its[b].order {
					return its[a].order < its[b].order
				}
				return its[a].idx < its[b].idx
			})
			names := make([]string, len(its))
			for i, x := range its {
				names[i] = x.title
			}
			part := strings.Join(names, ", ")
			if n, ok := placementNouns[strings.Fields(k)[0]]; ok {
				part += " " + n[min(len(its), 2)-1]
			}
			parts = append(parts, part)
		}
		if len(parts) > 0 {
			out = append(out, sc.name+": "+strings.Join(parts, "; "))
		}
	}
	return out
}
