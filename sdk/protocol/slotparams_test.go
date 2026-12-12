package protocol

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestCheckSlotParams(t *testing.T) {
	cases := []struct {
		slot   manifest.Slot
		params map[string]string
		ok     bool
	}{
		{manifest.SlotNavPage, nil, true},
		{manifest.SlotNavPage, map[string]string{"check": "db1"}, true},
		{manifest.SlotNavPage, map[string]string{"alert": "k"}, true},
		{manifest.SlotNavPage, map[string]string{"a": "1", "b": "2"}, false},
		{manifest.SlotAlertSection, map[string]string{"alert": "disk:/ data"}, true},
		{manifest.SlotAlertSection, nil, false},
		{manifest.SlotAlertSection, map[string]string{"check": "x"}, false},
		{manifest.SlotAlertSection, map[string]string{"alert": "k", "x": "y"}, false},
		{manifest.SlotAlertSection, map[string]string{"alert": "a‮b"}, false},
		{manifest.SlotAlertSection, map[string]string{"alert": ""}, false},
		{manifest.SlotContainerSection, map[string]string{"alert": "k"}, false},
		{manifest.SlotContainerSection, nil, true},
		{manifest.SlotDashboardPanel, map[string]string{"check": "x"}, false},
	}
	for _, c := range cases {
		if err := CheckSlotParams(c.slot, c.params); (err == nil) != c.ok {
			t.Errorf("%s %v: err %v, want ok %v", c.slot, c.params, err, c.ok)
		}
	}
}
