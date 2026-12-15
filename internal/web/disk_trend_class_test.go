package web

import "testing"

func TestDiskTrendClassNeutralWhenUnknown(t *testing.T) {
	if got := diskTrendClass(0, false); got == "dn" || got == "up" {
		t.Errorf("unknown trend class = %q", got)
	}
	if diskTrendClass(5, true) != "up" || diskTrendClass(90, true) != "dn" {
		t.Error("known trend classes changed")
	}
}
