package plugin

import (
	"slices"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func widenedPerms(granted, next map[manifest.Permission]manifest.PermScope) []manifest.Permission {
	var out []manifest.Permission
	for p, n := range next {
		g := granted[p]
		wider := n.Unattended && !g.Unattended
		for _, c := range [][2][]string{{g.Verbs, n.Verbs}, {g.Flags, n.Flags}, {g.Names, n.Names}} {
			for _, v := range c[1] {
				wider = wider || !slices.Contains(c[0], v)
			}
		}
		if wider {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}
