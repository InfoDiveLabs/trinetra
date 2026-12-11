package manifest

import (
	"reflect"
	"testing"
)

const (
	restartAction = `{"id":"restart","label":"Restart","min_role":"admin","permission":"docker.control","mutating":true,"verb":"restart"}`
	startAction   = `{"id":"start","label":"Start","min_role":"admin","permission":"docker.control","mutating":true,"verb":"start"}`
)

func containersSlots(order string, states string) string {
	return `{"slot":"container.action","id":"stop","title":"Stop"` + order + states + `},` +
		`{"slot":"container.action","id":"start","title":"Start"` + order + `},` +
		`{"slot":"container.action","id":"restart","title":"Restart"},` +
		`{"slot":"container.section","id":"recent","title":"Recent actions"},` +
		`{"slot":"nav.page","id":"x","title":"X","section":"monitor"},` +
		`{"slot":"nav.page","id":"y","title":"Y"}`
}

func TestPlacements(t *testing.T) {
	actions := stopAction + "," + startAction + "," + restartAction
	m := manifestWith(t, "^1.5", containersSlots("", ""), actions)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{"action container restart", "action container start", "action container stop", "nav monitor x", "section container recent"}
	if got := Placements(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	moved := manifestWith(t, "^1.5", containersSlots(`,"order":5`, `,"states":["running"]`), actions)
	if got := Placements(moved); !reflect.DeepEqual(got, want) {
		t.Fatalf("order/states changed placements: %q", got)
	}
	old := manifestWith(t, "^1.4", `{"slot":"container.action","id":"stop","title":"Stop"},{"slot":"container.section","id":"recent","title":"R"},{"slot":"nav.page","id":"y","title":"Y"}`, stopAction)
	if got := Placements(old); got != nil {
		t.Fatalf("below 1.5: %q", got)
	}
}

func TestPlacementsEveryKind(t *testing.T) {
	m := manifestWith(t, "^1.5", `{"slot":"alert.action","id":"a1","title":"A","action":"draft"},`+
		`{"slot":"error.action","id":"draft","title":"D"},`+
		`{"slot":"node.action","id":"n1","title":"N","action":"draft"},{"slot":"node.action","id":"n2","title":"N","action":"draft"},`+
		`{"slot":"service.column","id":"svc","title":"S"},{"slot":"alert.section","id":"why","title":"W"},`+
		`{"slot":"host.section","id":"h","title":"H"},{"slot":"dashboard.stat","id":"up","title":"U"},`+
		`{"slot":"dashboard.panel","id":"p","title":"P"},{"slot":"nav.page","id":"cfg","title":"C","section":"settings"},`+
		`{"slot":"nav.page","id":"plg","title":"P","section":"plugins"}`, draftAction)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{"action alert draft", "action error draft", "action node draft", "column service svc",
		"nav settings cfg", "section alert why", "section host h", "stat dashboard up"}
	if got := Placements(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}
