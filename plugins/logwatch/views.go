package main

import (
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const emptyHint = `No rules configured. Add lines in the plugin settings, for example: web-errors container=web* match="ERROR|panic" severity=critical`

func threshold(r Rule) string {
	if r.Count > 1 {
		return fmt.Sprintf("%d in %s", r.Count, r.Within)
	}
	return "any match"
}

// RulesPage renders the nav page: problems, firing alerts and one row per rule.
func RulesPage(v view) []pluginsdk.Widget {
	var out []pluginsdk.Widget
	if len(v.notes) > 0 {
		out = append(out, pluginsdk.Text("Problems", strings.Join(v.notes, "\n")))
	}
	if len(v.rules) == 0 {
		return append(out, pluginsdk.Text("Logwatch", emptyHint))
	}
	firing := map[string][]string{}
	var items []pluginsdk.StatusItem
	for _, a := range v.actives {
		firing[a.Rule] = append(firing[a.Rule], a.Container)
		items = append(items, pluginsdk.StatusItem{Name: a.Rule + " in " + a.Container, State: "down",
			Detail: "last match " + a.Last.UTC().Format("15:04:05 UTC")})
	}
	if len(items) == 0 {
		items = []pluginsdk.StatusItem{{Name: "No rule is firing", State: "up"}}
	}
	out = append(out, pluginsdk.Status("Firing", items...))
	rows := make([][]string, 0, len(v.rules))
	for _, r := range v.rules {
		state := "ok"
		if c := firing[r.Name]; len(c) > 0 {
			state = "firing: " + strings.Join(c, ", ")
		}
		rows = append(rows, []string{r.Name, r.Container, r.MatchSrc, threshold(r), r.Severity, fmt.Sprint(v.counts[r.Name]), state})
	}
	return append(out, pluginsdk.Table("Rules", []string{"Rule", "Container", "Match", "Fires on", "Severity", "Matches last poll", "State"}, rows))
}
