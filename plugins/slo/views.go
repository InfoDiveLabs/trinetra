package main

import (
	"fmt"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const emptyHint = "No objectives configured. Add lines in the plugin settings, for example: web series=plugin.uptime.check.web.up good=\"== 1\" target=99.9 window=30d"

// ObjectivesPage renders the nav page: notes, an objectives table and a budget chart.
func ObjectivesPage(objs []Objective, st map[string]ObjState, notes []string) []pluginsdk.Widget {
	if len(objs) == 0 && len(notes) == 0 {
		return []pluginsdk.Widget{pluginsdk.Text("Objectives", emptyHint)}
	}
	var out []pluginsdk.Widget
	if len(notes) > 0 {
		out = append(out, pluginsdk.Text("Settings problems", joinErrs(notes)))
	}
	if len(objs) == 0 {
		return append(out, pluginsdk.Text("Objectives", emptyHint))
	}
	rows := make([][]string, 0, len(objs))
	var series []pluginsdk.SeriesRef
	for _, o := range objs {
		s := st[o.Name]
		row := []string{o.Name, o.Series, fmt.Sprintf("%g%% over %s", o.Target, windowText(o.Window)), "-", "-", "-", "-", stateText(s)}
		if v := s.Verdict; s.Err == "" {
			if v.HasBudget {
				row[3] = fmt.Sprintf("%.3f%%", v.GoodPct)
				row[4] = fmt.Sprintf("%.1f%%", v.Remaining)
			}
			if v.HasBurn1h {
				row[5] = fmt.Sprintf("%.2f", v.Burn1h)
			}
			if v.HasBurn6h {
				row[6] = fmt.Sprintf("%.2f", v.Burn6h)
			}
		}
		rows = append(rows, row)
		if len(series) < pluginsdk.MaxSeriesPerChart {
			series = append(series, pluginsdk.Series(fmt.Sprintf(budgetSeriesFmt, o.Name), o.Name))
		}
	}
	return append(out,
		pluginsdk.Table("Objectives", []string{"Name", "Series", "Target", "Good", "Budget left", "Burn 1h", "Burn 6h", "State"}, rows),
		pluginsdk.Timeseries("Error budget remaining", "%", series...))
}

func stateText(s ObjState) string {
	switch {
	case s.Err != "":
		return "error: " + s.Err
	case !s.Checked:
		return "waiting for first run"
	case !s.Verdict.HasBudget:
		return "no data"
	case s.Fast:
		return "fast burn"
	case s.Slow:
		return "slow burn"
	case s.Verdict.Remaining < 0:
		return "budget spent"
	}
	return "ok"
}
