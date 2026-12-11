package manifest

import "slices"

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

// PlacementsAs15 lists the placements m would declare if its host_api floor were 1.5, which is what a plugin lowering its floor gives up.
func PlacementsAs15(m Manifest) []string {
	m.HostAPI = "^1.5"
	return Placements(m)
}
