package plugin

import "testing"

func TestHasBidiOrC1(t *testing.T) {
	for _, s := range []string{"a‮b", "\u0085", "\u009f", "x‎", "‏", "‪", "⁦", "⁩", "a\u061cb"} {
		if !HasBidiOrC1(s) {
			t.Errorf("%q not flagged", s)
		}
	}
	for _, s := range []string{"", "plain", "naïve ✓ 日本", " ", "⁰", " "} {
		if HasBidiOrC1(s) {
			t.Errorf("%q flagged", s)
		}
	}
}
