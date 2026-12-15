package manifest

import (
	"slices"
	"strings"
)

// Slot names a place in the UI a plugin can fill.
type Slot string

const (
	SlotSettingsForm     Slot = "settings.form"
	SlotNavPage          Slot = "nav.page"
	SlotDashboardPanel   Slot = "dashboard.panel"
	SlotContainerSection Slot = "container.section"
	SlotContainerAction  Slot = "container.action"
	SlotHostSection      Slot = "host.section"
	SlotAlertRules       Slot = "alert.rules"

	SlotNodeAction      Slot = "node.action"
	SlotAlertAction     Slot = "alert.action"
	SlotErrorAction     Slot = "error.action"
	SlotContainerColumn Slot = "container.column"
	SlotServiceColumn   Slot = "service.column"
	SlotProcessColumn   Slot = "process.column"
	SlotNodeColumn      Slot = "node.column"
	SlotAlertColumn     Slot = "alert.column"
	SlotErrorColumn     Slot = "error.column"
	SlotAlertSection    Slot = "alert.section"
	SlotDashboardStat   Slot = "dashboard.stat"
)

// V1Slots lists every v1 slot.
var V1Slots = []Slot{SlotSettingsForm, SlotNavPage, SlotDashboardPanel, SlotContainerSection, SlotContainerAction, SlotHostSection, SlotAlertRules,
	SlotNodeAction, SlotAlertAction, SlotErrorAction, SlotContainerColumn, SlotServiceColumn, SlotProcessColumn, SlotNodeColumn,
	SlotAlertColumn, SlotErrorColumn, SlotAlertSection, SlotDashboardStat}

// HostRendered reports whether the host renders s from config_schema without calling the plugin.
func (s Slot) HostRendered() bool { return s == SlotSettingsForm || s == SlotAlertRules }

// RowAction reports whether s is a row-action slot on a core table.
func (s Slot) RowAction() bool { return s.known() && strings.HasSuffix(string(s), ".action") }

// RowColumn reports whether s is a column slot on a core table.
func (s Slot) RowColumn() bool { return s.known() && strings.HasSuffix(string(s), ".column") }

// Object is the core object s attaches to, or "" for none.
func (s Slot) Object() string {
	if !s.known() {
		return ""
	}
	obj, _, _ := strings.Cut(string(s), ".")
	switch obj {
	case "container", "service", "process", "node", "alert", "error", "host", "dashboard":
		return obj
	}
	return ""
}

func (s Slot) known() bool { return slices.Contains(V1Slots, s) }

// ColumnReadPerm is the read permission a plugin needs for column slot s to be filled, or "" when s is not a column.
func ColumnReadPerm(s Slot) Permission {
	if !s.RowColumn() {
		return ""
	}
	switch s.Object() {
	case "container":
		return PermDockerRead
	case "service":
		return PermSystemdRead
	case "process":
		return PermProcRead
	case "node":
		return PermFleetRead
	case "alert":
		return PermAlertsRead
	case "error":
		return PermErrorsRead
	}
	return ""
}

// NeedsHostAPI15 reports whether a slot of kind s with the given nav section exists only from host_api 1.5: alert sections and nav pages placed under Monitor or Settings.
func (s Slot) NeedsHostAPI15(section string) bool {
	return s == SlotAlertSection || s == SlotNavPage && (section == "monitor" || section == "settings")
}
