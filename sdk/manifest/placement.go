package manifest

import (
	"slices"
	"strings"
)

// Placements lists the core-screen placements m declares in canonical form, sorted; nil below host_api 1.5.
func Placements(m Manifest) []string {
	if !floorAtLeast(m.HostAPI, 1, 5) {
		return nil
	}
	var out []string
	for _, s := range m.Contributes.Slots {
		obj := s.Slot.Object()
		switch {
		case s.Slot.RowAction():
			out = append(out, "action "+obj+" "+s.ActionID())
		case s.Slot.RowColumn():
			out = append(out, "column "+obj+" "+s.ID)
		case s.Slot == SlotAlertSection || s.Slot == SlotContainerSection || s.Slot == SlotHostSection:
			out = append(out, "section "+obj+" "+s.ID)
		case s.Slot == SlotDashboardStat:
			out = append(out, "stat dashboard "+s.ID)
		case s.Slot == SlotNavPage && (s.Section == "monitor" || s.Section == "settings"):
			out = append(out, "nav "+s.Section+" "+s.ID)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// EffectivePlacements is what the consent model covers: the declared placements from host_api 1.5, and below that the placements the plugin's section and nav slots already give it, in the same canonical form.
func EffectivePlacements(m Manifest) []string {
	if floorAtLeast(m.HostAPI, 1, 5) {
		return Placements(m)
	}
	m.HostAPI = "^1.5"
	return slices.DeleteFunc(Placements(m), func(l string) bool {
		return !strings.HasPrefix(l, "section container ") && !strings.HasPrefix(l, "section host ") && !strings.HasPrefix(l, "nav ")
	})
}
