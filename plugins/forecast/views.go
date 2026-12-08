package main

import (
	"fmt"
	"math"
	"sort"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const emptyHint = "No forecast yet. Disk, memory and ZFS history is read every 15 minutes, and a trend needs at least 48 hours of samples."

func daysText(d float64) string {
	switch {
	case d < 1:
		return fmt.Sprintf("%.0f hours", math.Max(1, d*24))
	case d < 10:
		return fmt.Sprintf("%.1f days", d)
	}
	return fmt.Sprintf("%.0f days", d)
}

func stateText(r Row) string {
	switch {
	case r.Err != "":
		return "history unavailable"
	case r.F.State == stateSteady:
		return "steady"
	case r.F.State == stateTooFew:
		return "not enough data"
	case r.F.State == stateStale:
		return "no recent data"
	}
	return ""
}

// CapacityPage renders the nav page: one table row per resource.
func CapacityPage(rows []Row, warn float64) []pluginsdk.Widget {
	if len(rows) == 0 {
		return []pluginsdk.Widget{pluginsdk.Text("Capacity forecast", emptyHint)}
	}
	sorted := append([]Row(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		af, bf := a.F.State == stateFilling && a.Err == "", b.F.State == stateFilling && b.Err == ""
		if af != bf {
			return af
		}
		return af && a.F.Days < b.F.Days
	})
	out := make([][]string, 0, len(sorted))
	for _, r := range sorted {
		now, growth, days, date := "-", "-", "-", "-"
		if r.Err == "" && r.F.Now > 0 {
			now = fmt.Sprintf("%.1f%%", r.F.Now)
		}
		switch {
		case r.Err != "":
			days = stateText(r)
		case r.F.State == stateFilling:
			growth = fmt.Sprintf("%+.2f%%", r.F.PerDay)
			days = daysText(r.F.Days)
			date = r.F.Full.UTC().Format("2006-01-02")
		case r.F.State == stateSteady:
			growth = fmt.Sprintf("%+.2f%%", r.F.PerDay)
			days = stateText(r)
		default:
			days = stateText(r)
		}
		out = append(out, []string{r.Label, now, growth, days, date})
	}
	return []pluginsdk.Widget{
		pluginsdk.Text("How to read this", fmt.Sprintf("Growth is the median rate over the last 7 days, ignoring history before the last drop of 5 points or more. A warning is raised when a resource is within %.0f days of full, critical within 3.", warn)),
		pluginsdk.Table("Capacity", []string{"Resource", "Now", "Growth per day", "Days to full", "Projected full date"}, out),
	}
}

// Overview renders the dashboard panel: the soonest resource to fill and the days-to-full graph.
func Overview(rows []Row, warn float64) []pluginsdk.Widget {
	var soonest *Row
	var series []pluginsdk.SeriesRef
	for i := range rows {
		r := &rows[i]
		if r.Err != "" || r.F.State != stateFilling {
			continue
		}
		if soonest == nil || r.F.Days < soonest.F.Days {
			soonest = r
		}
		if len(series) < pluginsdk.MaxSeriesPerChart {
			series = append(series, pluginsdk.Series(r.Name+".days_to_full", r.Label))
		}
	}
	if len(rows) == 0 {
		return []pluginsdk.Widget{pluginsdk.Text("Capacity forecast", emptyHint)}
	}
	if soonest == nil {
		return []pluginsdk.Widget{pluginsdk.StatTone(pluginsdk.Stat("Next to fill", "None", ""), "ok")}
	}
	tone := "ok"
	switch {
	case soonest.F.Days <= critDays:
		tone = "bad"
	case soonest.F.Days <= warn:
		tone = "warn"
	}
	return []pluginsdk.Widget{
		pluginsdk.StatTone(pluginsdk.Stat("Next to fill: "+soonest.Label, daysText(soonest.F.Days), ""), tone),
		pluginsdk.Timeseries("Days to full", "days", series...),
	}
}
