package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type selectorOpt struct {
	Value, Label string
	Checked      bool
}

type nameOpt struct {
	Name    string
	Checked bool
}

type pickerView struct {
	Field     string
	Kind      string
	Selectors []selectorOpt
	Names     []nameOpt
	Text      string
}

var selectorLabels = map[string]string{"all": "All", "label": "Only labelled trinetra.control=true"}

// buildPicker returns the target picker for p, or nil when p takes no targets; cur preselects what is already granted.
func buildPicker(p manifest.Permission, inv map[string][]string, cur []string) *pickerView {
	in := manifest.InfoOf(p)
	if in.Targets == "" {
		return nil
	}
	pv := &pickerView{Field: "targets." + string(p), Kind: in.Targets}
	for _, s := range in.Selectors {
		if l, ok := selectorLabels[s]; ok {
			pv.Selectors = append(pv.Selectors, selectorOpt{Value: s, Label: l, Checked: slices.Contains(cur, s)})
		}
	}
	if len(pv.Selectors) > 0 {
		pv.Selectors = append(pv.Selectors, selectorOpt{Label: "Only the names below", Checked: len(cur) > 0 && !slices.ContainsFunc(cur, func(c string) bool { return selectorLabels[c] != "" })})
	}
	listed := map[string]bool{}
	for _, n := range inv[in.Targets] {
		listed[n] = true
		pv.Names = append(pv.Names, nameOpt{Name: n, Checked: slices.Contains(cur, n)})
	}
	var rest []string
	for _, c := range cur {
		if !listed[c] && selectorLabels[c] == "" {
			rest = append(rest, c)
		}
	}
	pv.Text = strings.Join(rest, ", ")
	return pv
}

func inventoryNames(r *http.Request, d Deps) map[string][]string {
	api := apiFor(r, d)
	if api == nil {
		return nil
	}
	v, err := api.Monitoring()
	if err != nil {
		return nil
	}
	inv := map[string][]string{}
	for _, c := range v.Containers {
		inv["containers"] = append(inv["containers"], c.Name)
	}
	for _, u := range v.Units {
		inv["units"] = append(inv["units"], u.Name)
	}
	return inv
}

// attachPickers adds each line's picker, preselecting the targets in cur.
func attachPickers(lines []permLine, inv map[string][]string, cur map[manifest.Permission][]string) {
	for i := range lines {
		lines[i].Picker = buildPicker(manifest.Permission(lines[i].Name), inv, cur[manifest.Permission(lines[i].Name)])
	}
}

// keptTargets returns the stored targets an enable of st keeps when the form names none.
func keptTargets(st plugin.Status) map[manifest.Permission][]string {
	if st.State != plugin.StateEnabled && st.State != plugin.StateFailed {
		return nil
	}
	return manifest.TargetsOf(st.GrantedScope)
}

// targetsFromForm collects the picked targets of each target-taking permission in perms; with keepEmpty a permission with no choice is included, to clear it.
func targetsFromForm(f url.Values, perms []manifest.Permission, keepEmpty bool) map[manifest.Permission][]string {
	var out map[manifest.Permission][]string
	for _, p := range perms {
		if manifest.InfoOf(p).Targets == "" {
			continue
		}
		var list []string
		for _, v := range f["targets."+string(p)] {
			for _, t := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
				if !slices.Contains(list, t) {
					list = append(list, t)
				}
			}
		}
		if len(list) == 0 && !keepEmpty {
			continue
		}
		if out == nil {
			out = map[manifest.Permission][]string{}
		}
		out[p] = list
	}
	return out
}

type tierGroup struct {
	Label string
	Perms []permLine
}

var tierHeadings = map[string]string{"critical": "Critical", "high": "High", "medium": "Medium", "low": "Low"}

// groupByTier splits lines, already ordered highest tier first, into one group per tier.
func groupByTier(lines []permLine) []tierGroup {
	var out []tierGroup
	for _, l := range lines {
		label := tierHeadings[l.Tier]
		if n := len(out); n == 0 || out[n-1].Label != label {
			out = append(out, tierGroup{Label: label})
		}
		out[len(out)-1].Perms = append(out[len(out)-1].Perms, l)
	}
	return out
}

// highestPerm is the permission with the highest tier among ps, ties broken by name.
func highestPerm(ps []manifest.Permission) manifest.Permission {
	var best manifest.Permission
	for _, p := range ps {
		if best == "" || manifest.InfoOf(p).Tier > manifest.InfoOf(best).Tier || manifest.InfoOf(p).Tier == manifest.InfoOf(best).Tier && p < best {
			best = p
		}
	}
	return best
}
