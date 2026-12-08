package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const (
	emptyHint = "No alerts fired in the last 7 days, so there is nothing to quiet."
	maxRows   = 200
)

func duration(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm %ds", sec/60, sec%60)
	case sec < 86400:
		return fmt.Sprintf("%dh %dm", sec/3600, sec%3600/60)
	}
	return fmt.Sprintf("%dd %dh", sec/86400, sec%86400/3600)
}

// NoisePage renders the nav page: problems and notes, then one row per alert key sorted by fires.
func NoisePage(res result, problem string, loc *time.Location) []pluginsdk.Widget {
	var out []pluginsdk.Widget
	var notes []string
	if problem != "" {
		notes = append(notes, problem)
	}
	if res.truncated {
		notes = append(notes, fmt.Sprintf("The history was cut off at %d events, so only alerts since %s are counted.", maxPages*pageSize, time.Unix(res.oldest, 0).In(loc).Format("2006-01-02 15:04 MST")))
	}
	if len(notes) > 0 {
		out = append(out, pluginsdk.Text("Notes", strings.Join(notes, "\n")))
	}
	if !res.loaded {
		if problem != "" {
			return out
		}
		return append(out, pluginsdk.Text("Alert noise", "Reading the alert history. This page fills in a few seconds after the plugin starts."))
	}
	if len(res.stats) == 0 {
		return append(out, pluginsdk.Text("Alert noise", emptyHint))
	}
	rows := make([][]string, 0, len(res.stats))
	for _, s := range res.stats {
		if len(rows) == maxRows {
			break
		}
		flap, ttr, fast := "no", "-", "-"
		if s.Flapping {
			flap = "yes"
		}
		if s.Cycles > 0 {
			ttr = duration(s.MedianTTR)
			fast = fmt.Sprintf("%.0f%%", s.FastShare*100)
		}
		open := ""
		if s.Open > 0 {
			open = "still firing"
		}
		rows = append(rows, []string{s.Key, fmt.Sprint(s.Fires), flap, ttr, fast, open, strings.Join(s.Suggestions, " ")})
	}
	out = append(out, pluginsdk.Table("Alerts in the last 7 days, most fires first", []string{"Alert", "Fires", "Flapping", "Median time to recover", "Recovered within 2 min", "State", "Suggestions"}, rows))
	if len(res.stats) > maxRows {
		out = append(out, pluginsdk.Text("More alerts", fmt.Sprintf("%d more alerts with fewer fires are not shown.", len(res.stats)-maxRows)))
	}
	return append(out, pluginsdk.Text("About these numbers", fmt.Sprintf("Updated %s from %d alert events. Flapping means 4 fire and recover cycles inside one hour. Recovery times count only alerts that recovered. Hours are in the local time of this host.", res.at.In(loc).Format("2006-01-02 15:04 MST"), res.events)))
}
