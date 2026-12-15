package plugin

import "github.com/InfoDiveLabs/trinetra/sdk/protocol"

// HasBidiOrC1 reports whether s holds a C1 control or a bidi control that can reorder displayed text.
func HasBidiOrC1(s string) bool { return protocol.HasBidiOrC1(s) }
