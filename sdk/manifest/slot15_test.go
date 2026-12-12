package manifest

import (
	"fmt"
	"strings"
	"testing"
)

const (
	stopAction   = `{"id":"stop","label":"Stop","min_role":"admin","permission":"docker.control","mutating":true,"verb":"stop"}`
	draftAction  = `{"id":"draft","label":"Draft","min_role":"responder","mutating":true}`
	updateAction = `{"id":"up","label":"Update","min_role":"admin","permission":"docker.update","mutating":true,"verb":"update"}`
)

func manifestJSON(hostAPI, slots, actions string) string {
	return fmt.Sprintf(`{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Acme","description":"d",
"host_api":%q,"permissions":["docker.control","docker.update"],
"scope":{"docker.control":{"verbs":["start","stop","restart"]},"docker.update":{"verbs":["update"]}},
"binaries":[{"os":"linux","arch":"amd64","sha256":"%s","size":10}],
"contributes":{"slots":[%s],"actions":[%s]}}`, hostAPI, strings.Repeat("a", 64), slots, actions)
}

func manifestWith(t *testing.T, hostAPI, slots, actions string) Manifest {
	t.Helper()
	m, err := DecodeLoose([]byte(manifestJSON(hostAPI, slots, actions)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func joinSlots(n int, f func(i int) string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = f(i)
	}
	return strings.Join(parts, ",")
}

func TestSlot15Validation(t *testing.T) {
	nineStates := `{"slot":"container.action","id":"stop","title":"Stop","states":["a","b","c","d","e","f","g","h","i"]}`
	threeContainerColumns := joinSlots(3, func(i int) string {
		return fmt.Sprintf(`{"slot":"container.column","id":"c%d","title":"C"}`, i)
	})
	nineNodeActions := joinSlots(9, func(i int) string {
		return fmt.Sprintf(`{"slot":"node.action","id":"a%d","title":"A","action":"draft"}`, i)
	})
	nineContainerActions := joinSlots(9, func(i int) string {
		return fmt.Sprintf(`{"slot":"container.action","id":"a%d","title":"A"}`, i)
	})
	nineActions := joinSlots(9, func(i int) string {
		return fmt.Sprintf(`{"id":"a%d","label":"A","min_role":"responder","mutating":true}`, i)
	})
	cases := []struct{ name, slots, actions, hostAPI, wantErr string }{
		{"row action ok", `{"slot":"container.action","id":"stop","title":"Stop","states":["running"],"order":20}`, stopAction, "^1.5", ""},
		{"action by field", `{"slot":"error.action","id":"e","title":"Draft","action":"draft"}`, draftAction, "^1.5", ""},
		{"unknown action", `{"slot":"alert.action","id":"x","title":"X"}`, "", "^1.5", `slot alert.action/x names no declared action`},
		{"container action unknown", `{"slot":"container.action","id":"x","title":"X"}`, "", "^1.4", `slot container.action/x names no declared action`},
		{"ticketed off container", `{"slot":"node.action","id":"stop","title":"Stop"}`, stopAction, "^1.5", `ticketed action`},
		{"ticketed on projects", `{"slot":"container.action","id":"up","title":"Update"}`, updateAction, "^1.5", `must act on containers`},
		{"service.action gone", `{"slot":"service.action","id":"a","title":"A"}`, "", "^1.5", `slot "service.action" is unknown`},
		{"order range", `{"slot":"nav.page","id":"p","title":"P","order":1000}`, "", "^1.5", `order must be 0-999`},
		{"order negative", `{"slot":"nav.page","id":"p","title":"P","order":-1}`, "", "^1.5", `order must be 0-999`},
		{"bad section", `{"slot":"nav.page","id":"p","title":"P","section":"fleet"}`, "", "^1.5", `section`},
		{"good section", `{"slot":"nav.page","id":"p","title":"P","section":"monitor","icon":"bell"}`, "", "^1.5", ""},
		{"unknown icon accepted", `{"slot":"nav.page","id":"p","title":"P","icon":"zzz"}`, "", "^1.5", ""},
		{"bad state", `{"slot":"container.action","id":"stop","title":"Stop","states":["Running!"]}`, stopAction, "^1.5", `state`},
		{"long state", `{"slot":"container.action","id":"stop","title":"Stop","states":["` + strings.Repeat("a", 33) + `"]}`, stopAction, "^1.5", `state`},
		{"nine states", nineStates, stopAction, "^1.5", `at most 8 states`},
		{"bad align", `{"slot":"node.column","id":"c","title":"C","align":"left"}`, "", "^1.5", `align`},
		{"good align", `{"slot":"node.column","id":"c","title":"C","align":"end"}`, "", "^1.5", ""},
		{"three columns one object", threeContainerColumns, "", "^1.5", `at most 2 column slots`},
		{"nine row actions one object", nineNodeActions, draftAction, "^1.5", `at most 8 row-action slots`},
		{"nine container actions at 1.4", nineContainerActions, nineActions, "^1.4", ""},
		{"nine container actions at 1.5", nineContainerActions, nineActions, "^1.5", `at most 8 row-action slots`},
		{"duplicate state", `{"slot":"container.action","id":"stop","title":"Stop","states":["running","running"]}`, stopAction, "^1.5", `listed twice`},
		{"bad icon", `{"slot":"nav.page","id":"p","title":"P","icon":"Bell!"}`, "", "^1.5", `icon "Bell!" must be`},
		{"three sections", joinSlots(3, func(i int) string { return fmt.Sprintf(`{"slot":"alert.section","id":"s%d","title":"S"}`, i) }), "", "^1.5", `at most 2 alert.section`},
		{"three stats", joinSlots(3, func(i int) string { return fmt.Sprintf(`{"slot":"dashboard.stat","id":"s%d","title":"S"}`, i) }), "", "^1.5", `at most 2 dashboard.stat`},
		{"field on wrong slot", `{"slot":"nav.page","id":"p","title":"P","states":["x"]}`, "", "^1.5", `states applies only to`},
		{"action on column", `{"slot":"node.column","id":"c","title":"C","action":"draft"}`, draftAction, "^1.5", `action applies only to`},
		{"align on action", `{"slot":"alert.action","id":"draft","title":"D","align":"end"}`, draftAction, "^1.5", `align applies only to`},
		{"section on column", `{"slot":"node.column","id":"c","title":"C","section":"monitor"}`, "", "^1.5", `section applies only to`},
		{"icon on stat", `{"slot":"dashboard.stat","id":"s","title":"S","icon":"bell"}`, "", "^1.5", `icon applies only to`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := manifestWith(t, c.hostAPI, c.slots, c.actions).Validate()
			if c.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("got %v, want %q", err, c.wantErr)
			}
		})
	}
}

func TestSlotClassification(t *testing.T) {
	newSlots := map[Slot]string{
		SlotNodeAction: "node.action", SlotAlertAction: "alert.action", SlotErrorAction: "error.action",
		SlotContainerColumn: "container.column", SlotServiceColumn: "service.column", SlotProcessColumn: "process.column",
		SlotNodeColumn: "node.column", SlotAlertColumn: "alert.column", SlotErrorColumn: "error.column",
		SlotAlertSection: "alert.section", SlotDashboardStat: "dashboard.stat",
	}
	for s, name := range newSlots {
		if string(s) != name {
			t.Errorf("%s != %s", s, name)
		}
		found := false
		for _, v := range V1Slots {
			found = found || v == s
		}
		if !found {
			t.Errorf("%s not in V1Slots", s)
		}
	}
	for _, s := range []Slot{SlotContainerAction, SlotNodeAction, SlotAlertAction, SlotErrorAction} {
		if !s.RowAction() || s.RowColumn() {
			t.Errorf("%s should be a row action", s)
		}
	}
	for _, s := range []Slot{SlotContainerColumn, SlotServiceColumn, SlotProcessColumn, SlotNodeColumn, SlotAlertColumn, SlotErrorColumn} {
		if !s.RowColumn() || s.RowAction() {
			t.Errorf("%s should be a row column", s)
		}
	}
	for _, s := range []Slot{SlotNavPage, SlotContainerSection, SlotAlertSection, SlotDashboardStat, "service.action"} {
		if s.RowAction() || s.RowColumn() {
			t.Errorf("%s is neither", s)
		}
	}
	if SlotSettingsForm.HostRendered() != true || SlotAlertRules.HostRendered() != true || SlotDashboardStat.HostRendered() {
		t.Error("HostRendered changed")
	}
	objects := map[Slot]string{
		SlotContainerAction: "container", SlotContainerColumn: "container", SlotContainerSection: "container",
		SlotServiceColumn: "service", SlotProcessColumn: "process", SlotNodeAction: "node", SlotNodeColumn: "node",
		SlotAlertAction: "alert", SlotAlertColumn: "alert", SlotAlertSection: "alert", SlotErrorAction: "error",
		SlotErrorColumn: "error", SlotHostSection: "host", SlotDashboardStat: "dashboard", SlotDashboardPanel: "dashboard",
		SlotNavPage: "", SlotSettingsForm: "", "service.action": "", "bogus": "",
	}
	for s, want := range objects {
		if got := s.Object(); got != want {
			t.Errorf("%s.Object() = %q, want %q", s, got, want)
		}
	}
	perms := map[Slot]Permission{
		SlotContainerColumn: PermDockerRead, SlotServiceColumn: PermSystemdRead, SlotProcessColumn: PermProcRead,
		SlotNodeColumn: PermFleetRead, SlotAlertColumn: PermAlertsRead, SlotErrorColumn: PermErrorsRead,
		SlotNavPage: "", SlotContainerAction: "",
	}
	for s, want := range perms {
		if got := ColumnReadPerm(s); got != want {
			t.Errorf("ColumnReadPerm(%s) = %q, want %q", s, got, want)
		}
	}
}

func TestSlotDeclDefaults(t *testing.T) {
	d := SlotDecl{Slot: SlotAlertAction, ID: "x"}
	if d.ActionID() != "x" || d.SortOrder() != 500 {
		t.Fatal(d.ActionID(), d.SortOrder())
	}
	d.Action, d.Order = "draft", 20
	if d.ActionID() != "draft" || d.SortOrder() != 20 {
		t.Fatal(d.ActionID(), d.SortOrder())
	}
}

func TestSlotDeclJSONNames(t *testing.T) {
	m := manifestWith(t, "^1.5", `{"slot":"nav.page","id":"p","title":"P","order":7,"section":"settings","icon":"bell"},`+
		`{"slot":"node.action","id":"a","title":"A","action":"draft","states":["online"]},{"slot":"node.column","id":"c","title":"C","align":"center"}`, draftAction)
	s := m.Contributes.Slots
	if s[0].Order != 7 || s[0].Section != "settings" || s[0].Icon != "bell" || s[1].Action != "draft" || len(s[1].States) != 1 || s[2].Align != "center" {
		t.Fatalf("%+v", s)
	}
	b, err := validManifest().IdentityJSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{`"order"`, `"section"`, `"icon"`, `"action"`, `"states"`, `"align"`} {
		if strings.Contains(string(b), f) {
			t.Errorf("%s emitted for a zero value", f)
		}
	}
}
