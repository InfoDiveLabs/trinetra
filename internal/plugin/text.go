package plugin

import "strings"

// HasBidiOrC1 reports whether s holds a C1 control or a bidi control that can reorder displayed text.
func HasBidiOrC1(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r >= 0x80 && r <= 0x9f || r == 0x061c || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	})
}
