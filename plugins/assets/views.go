package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const (
	emptyHint      = "No items configured. Add lines in the plugin settings, for example: web-1 cost=12.50EUR/month renews=2027-03-01 provider=\"Hetzner\""
	renewalHorizon = 90
)

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Page renders the nav page: assets joined with the fleet roster, monthly totals per currency and upcoming renewals.
// fleetErr is shown when the roster could not be read.
func Page(items []Item, nodes []pluginsdk.NodeSummary, fleetErr string, now time.Time, warn int) []pluginsdk.Widget {
	if len(items) == 0 {
		return []pluginsdk.Widget{pluginsdk.Text("Assets", emptyHint)}
	}
	var out []pluginsdk.Widget
	if fleetErr != "" {
		out = append(out, pluginsdk.Text("Fleet", "Node state and version are unavailable: the fleet roster could not be read ("+fleetErr+")."))
	}
	byKey := map[string]pluginsdk.NodeSummary{}
	for _, n := range nodes {
		byKey[strings.ToLower(n.Name)] = n
		if _, taken := byKey[strings.ToLower(n.ID)]; !taken {
			byKey[strings.ToLower(n.ID)] = n
		}
	}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		state, ver := "-", "-"
		if n, ok := byKey[strings.ToLower(it.Name)]; ok {
			state, ver = dash(n.State), dash(n.Version)
		}
		cost, renews, days := "-", "-", "-"
		if it.Cost != nil {
			cost = it.Cost.String()
		}
		if it.HasRenewal() {
			renews = it.Renews.Format("2006-01-02")
			days = strconv.Itoa(DaysUntil(it.Renews, now))
		}
		rows = append(rows, []string{it.Name, state, ver, dash(it.Provider), cost, renews, days, dash(it.Note)})
	}
	out = append(out, pluginsdk.Table("Assets", []string{"Name", "State", "Version", "Provider", "Cost", "Renews", "Days left", "Note"}, rows))

	totals := Totals(items)
	trows := make([][]string, 0, len(totals))
	for _, t := range totals {
		trows = append(trows, []string{t.Currency, fmt.Sprintf("%.2f", t.Monthly), fmt.Sprintf("%.2f", t.Monthly*12)})
	}
	out = append(out, pluginsdk.Table("Cost per currency (not converted)", []string{"Currency", "Per month", "Per year"}, trows))

	var upcoming []Item
	for _, it := range items {
		if it.HasRenewal() && DaysUntil(it.Renews, now) <= renewalHorizon {
			upcoming = append(upcoming, it)
		}
	}
	sort.SliceStable(upcoming, func(i, j int) bool { return upcoming[i].Renews.Before(upcoming[j].Renews) })
	rrows := make([][]string, 0, len(upcoming))
	for _, it := range upcoming {
		d := DaysUntil(it.Renews, now)
		status := "later"
		switch {
		case d < 0:
			status = "overdue"
		case d <= warn:
			status = "due soon"
		}
		cost := "-"
		if it.Cost != nil {
			cost = it.Cost.String()
		}
		rrows = append(rrows, []string{it.Name, it.Renews.Format("2006-01-02"), strconv.Itoa(d), status, cost})
	}
	return append(out, pluginsdk.Table(fmt.Sprintf("Renewals within %d days", renewalHorizon), []string{"Name", "Date", "Days left", "Status", "Cost"}, rrows))
}
