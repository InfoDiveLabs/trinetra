package lint

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func scopeFindings(m plugin.Manifest) []Finding {
	var fs []Finding
	sc := m.Scope()
	for _, p := range sc.LogFiles {
		dir := filepath.Dir(p)
		if dir != plugin.DefaultLogRoot && !strings.HasPrefix(dir, plugin.DefaultLogRoot+"/") {
			fs = append(fs, Finding{Rule: "logfiles-root", Warn: true,
				Msg: fmt.Sprintf("log_files %q is outside %s; it installs only where the admin added this root (plugins.log_roots)", p, plugin.DefaultLogRoot)})
		}
	}
	if r := sc.Resources; r != nil {
		cm, cc, ct, _ := plugin.DefaultCeiling.Numbers()
		nm, nc, nt, err := r.Numbers()
		if err != nil {
			return fs
		}
		for _, x := range []struct {
			name      string
			got, max  int
			val, want string
		}{
			{"memory", nm, cm, r.Memory, plugin.DefaultCeiling.Memory},
			{"cpu", nc, cc, r.CPU, plugin.DefaultCeiling.CPU},
			{"tasks", nt, ct, fmt.Sprint(r.Tasks), fmt.Sprint(plugin.DefaultCeiling.Tasks)},
		} {
			if x.got > x.max {
				fs = append(fs, Finding{Rule: "resources-ceiling", Warn: true,
					Msg: fmt.Sprintf("resources %s %s is above the default host ceiling %s; the install is refused on a default host", x.name, x.val, x.want)})
			}
		}
	}
	return fs
}
