package manifest

import (
	"strings"
	"testing"
)

func TestSlotsNewIn15NeedTheFloor(t *testing.T) {
	cases := map[string]string{
		"alert.section": `{"slot":"alert.section","id":"s","title":"S"}`,
		"nav monitor":   `{"slot":"nav.page","id":"s","title":"S","section":"monitor"}`,
		"nav settings":  `{"slot":"nav.page","id":"s","title":"S","section":"settings"}`,
	}
	for name, slot := range cases {
		t.Run(name, func(t *testing.T) {
			m := manifestWith(t, "^1.4", slot, "")
			err := m.Validate()
			if err == nil || !strings.Contains(err.Error(), "host_api ^1.5") {
				t.Errorf("^1.4 accepted: %v", err)
			}
			if err := manifestWith(t, "^1.5", slot, "").Validate(); err != nil {
				t.Errorf("^1.5 refused: %v", err)
			}
		})
	}
	if err := manifestWith(t, "^1.4", `{"slot":"nav.page","id":"s","title":"S"}`, "").Validate(); err != nil {
		t.Errorf("a plain nav page at 1.4: %v", err)
	}
	if err := manifestWith(t, "^1.4", `{"slot":"container.section","id":"s","title":"S"}`, "").Validate(); err != nil {
		t.Errorf("a legacy section at 1.4: %v", err)
	}
}
