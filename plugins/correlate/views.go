package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const emptyHint = "No reports yet. A report is written about 5 minutes after each new alert, once the 5 minutes after it can be compared with the 24 hours before."

func clock(ts int64) string { return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05 UTC") }

func num(f float64) string { return fmt.Sprintf("%.4g", f) }

// ReportsPage renders the nav page: notes, a list of reports and, for the newest ones, a chart of the top movers and a detail table.
func ReportsPage(reports []Report, notes []string) []pluginsdk.Widget {
	var out []pluginsdk.Widget
	if len(notes) > 0 {
		out = append(out, pluginsdk.Text("Problems", strings.Join(notes, "\n")))
	}
	if len(reports) == 0 {
		return append(out, pluginsdk.Text("Correlate", emptyHint))
	}
	rows := make([][]string, 0, len(reports))
	for _, r := range reports {
		top := "none moved"
		if len(r.Movers) > 0 {
			top = r.Movers[0].Metric
		}
		rows = append(rows, []string{clock(r.Fired), r.Key, r.Severity, top, fmt.Sprint(len(r.Movers)), fmt.Sprint(len(r.Events))})
	}
	out = append(out, pluginsdk.Table("Recent alerts", []string{"Fired", "Alert", "Severity", "Top mover", "Movers", "Container events"}, rows))
	for i, r := range reports {
		if i == shownReports {
			break
		}
		out = append(out, detail(r)...)
	}
	return out
}

func detail(r Report) []pluginsdk.Widget {
	title := fmt.Sprintf("%s at %s", r.Key, clock(r.Fired))
	var out []pluginsdk.Widget
	if len(r.Movers) > 0 {
		refs := make([]pluginsdk.SeriesRef, len(r.Movers))
		for i, m := range r.Movers {
			refs[i] = pluginsdk.SeriesRef{Metric: m.Metric, Label: m.Metric}
		}
		out = append(out, pluginsdk.Timeseries("Top movers: "+title, "", refs...))
	}
	var rows [][]string
	for _, m := range r.Movers {
		rows = append(rows, []string{"series", m.Metric, fmt.Sprintf("z %+.1f, usual %s, peak %s at %s", m.Z, num(m.Baseline), num(m.Peak), clock(m.At))})
	}
	for _, e := range r.Events {
		rows = append(rows, []string{"container", e.Name, e.What + " at " + clock(e.At)})
	}
	if len(rows) == 0 {
		rows = [][]string{{"-", "-", "nothing moved by 3 or more robust deviations, no container changes"}}
	}
	if r.Skipped > 0 || r.Failed > 0 {
		rows = append(rows, []string{"note", fmt.Sprintf("%d examined", r.Examined), fmt.Sprintf("%d left out by the %d series limit, %d could not be read", r.Skipped, maxSeries, r.Failed)})
	}
	return append(out, pluginsdk.Table("Details: "+title, []string{"Kind", "Name", "What changed"}, rows))
}
