package pluginrt

import (
	"fmt"
	"slices"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// ConsentLines describes the capabilities m uses and provides for a consent screen; bound is keyed by name@major and names maps a plugin id to its display name.
func ConsentLines(m manifest.Manifest, bound map[string]capability.Bound, names func(id string) string) []string {
	name := func(id string) string {
		if names != nil {
			if n := names(id); n != "" {
				return n
			}
		}
		return id
	}
	var out, implied []string
	for _, q := range m.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		b, ok := bound[ref.Key()]
		if !ok {
			out = append(out, fmt.Sprintf("Uses %s: no provider is bound yet", ref.Key()))
			continue
		}
		c := b.Contract
		line := fmt.Sprintf("Uses %s from %s", c.Title, name(b.Provider))
		var extra []string
		if c.Description != "" {
			extra = append(extra, c.Description)
		}
		if len(c.Services) > 0 {
			methods := make([]string, len(c.Services))
			for i, s := range c.Services {
				methods[i] = s.Method
			}
			extra = append(extra, "can call: "+strings.Join(methods, ", "))
		}
		if len(extra) > 0 {
			line += ": " + strings.Join(extra, "; ")
		}
		out = append(out, line)
		for _, p := range c.RequiresPermissions {
			if !slices.Contains(m.Permissions, p) {
				implied = append(implied, fmt.Sprintf("%s — needed to use %s", p, c.Title))
			}
		}
	}
	for _, key := range m.Provides {
		title := key
		if b, ok := bound[key]; ok && b.Contract.Title != "" {
			title = b.Contract.Title
		}
		out = append(out, fmt.Sprintf("Provides %s to other plugins you approve", title))
	}
	return append(out, implied...)
}
