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
	defaultMaxAge  = 26 * time.Hour
	maxGuestRows   = 500
	recentBackups  = 15
	maxFailedRows  = 50
	notConfigured  = "Not configured. In the plugin settings set the Proxmox VE url, token id and token secret. Optionally add a Proxmox Backup Server url and token."
	waitingForPoll = "Waiting for the first poll."
)

// view is what the slot handlers render: the last data plus the problems and limits to explain.
type view struct {
	Data     *Data
	Picked   []Guest
	Lim      limits
	Problems []string
	Now      time.Time
	MaxAge   time.Duration
}

func uptimeText(secs float64) string {
	if secs <= 0 {
		return "-"
	}
	m := int64(secs / 60)
	h, d := m/60, m/1440
	switch {
	case d > 0 && h%24 == 0:
		return strconv.FormatInt(d, 10) + "d"
	case d > 0:
		return strconv.FormatInt(d, 10) + "d " + strconv.FormatInt(h%24, 10) + "h"
	case h > 0:
		return strconv.FormatInt(h, 10) + "h " + strconv.FormatInt(m%60, 10) + "m"
	case m > 0:
		return strconv.FormatInt(m, 10) + "m"
	}
	return "<1m"
}

func bytesText(b float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for b >= 1024 && i < len(units)-1 {
		b /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", b)
	}
	return fmt.Sprintf("%.1f %s", b, units[i])
}

func pctText(p float64) string {
	if p < 10 {
		return fmt.Sprintf("%.1f%%", p)
	}
	return fmt.Sprintf("%.0f%%", p)
}

func whenText(ts int64) string { return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04") }

func hint(v *view) []pluginsdk.Widget {
	if v == nil || v.Data == nil || (!v.Data.PVE.Configured && !v.Data.PBS.Configured) {
		return []pluginsdk.Widget{pluginsdk.Text("Proxmox", notConfigured)}
	}
	if v.Data.At.IsZero() {
		return []pluginsdk.Widget{pluginsdk.Text("Proxmox", waitingForPoll)}
	}
	return nil
}

func (v *view) notes(extra ...string) []string {
	n := append([]string(nil), v.Problems...)
	if l := v.Lim; l.GuestsShown < l.GuestsTotal {
		n = append(n, fmt.Sprintf("Graphs and series cover %d of %d guests (the plugin keeps at most %d so it stays under the host's series limit).", l.GuestsShown, l.GuestsTotal, maxGuestSeries))
	}
	if l := v.Lim; l.NodesShown < l.NodesTotal {
		n = append(n, fmt.Sprintf("Series cover %d of %d nodes.", l.NodesShown, l.NodesTotal))
	}
	if l := v.Lim; l.StorageShown < l.StorageTotal {
		n = append(n, fmt.Sprintf("Series cover %d of %d storages.", l.StorageShown, l.StorageTotal))
	}
	return append(n, extra...)
}

func sortedGuests(gs []Guest) []Guest {
	out := append([]Guest(nil), gs...)
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := out[i].Status == "running", out[j].Status == "running"
		if ri != rj {
			return ri
		}
		if ri && out[i].CPUPct != out[j].CPUPct {
			return out[i].CPUPct > out[j].CPUPct
		}
		if len(out[i].VMID) != len(out[j].VMID) {
			return len(out[i].VMID) < len(out[j].VMID)
		}
		return out[i].VMID < out[j].VMID
	})
	return out
}

func label(g Guest) string {
	if g.Name != "" {
		return g.Name
	}
	return g.VMID
}

func nodeStatus(ns []Node) pluginsdk.Widget {
	items := make([]pluginsdk.StatusItem, 0, len(ns))
	for _, n := range ns {
		it := pluginsdk.StatusItem{Name: n.Name, State: "down", Detail: "offline"}
		if n.Online {
			it.State = "up"
			it.Detail = fmt.Sprintf("CPU %s · memory %s · up %s", pctText(n.CPUPct), pctText(n.MemPct), uptimeText(n.Uptime))
		} else if n.Status != "" && n.Status != "offline" {
			it.Detail = n.Status
		}
		items = append(items, it)
	}
	return pluginsdk.Status("Nodes", items...)
}

func guestRows(gs []Guest) [][]string {
	rows := make([][]string, 0, len(gs))
	for _, g := range gs {
		row := []string{g.VMID, g.Name, g.Type, g.Node, g.Status, "-", "-", "-"}
		if g.Status == "running" {
			row[5], row[6], row[7] = pctText(g.CPUPct), pctText(g.MemPct), uptimeText(g.Uptime)
		}
		rows = append(rows, row)
	}
	return rows
}

func storageTable(ss []Storage) pluginsdk.Widget {
	sorted := append([]Storage(nil), ss...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].UsedPct > sorted[j].UsedPct })
	rows := make([][]string, 0, len(sorted))
	for _, s := range sorted {
		node, used, tot, p := s.Node, "-", "-", "-"
		if s.Shared {
			node = "shared"
		}
		if s.Active {
			used, tot, p = bytesText(s.Used), bytesText(s.Total), pctText(s.UsedPct)
		}
		rows = append(rows, []string{s.ID, node, s.Type, used, tot, p, s.Status})
	}
	return pluginsdk.Table("Storage", []string{"Storage", "Node", "Type", "Used", "Total", "Used %", "Status"}, rows)
}

func cpuCharts(v *view) []pluginsdk.Widget {
	var out []pluginsdk.Widget
	var running []Guest
	for _, g := range v.Picked {
		if g.Status == "running" {
			running = append(running, g)
		}
	}
	sort.SliceStable(running, func(i, j int) bool { return running[i].CPUPct > running[j].CPUPct })
	var gs []pluginsdk.SeriesRef
	for _, g := range running {
		if len(gs) == pluginsdk.MaxSeriesPerChart {
			break
		}
		gs = append(gs, pluginsdk.Series("vm."+idPart(g.VMID)+".cpu_pct", label(g)))
	}
	if len(gs) > 0 {
		out = append(out, pluginsdk.Timeseries("Guest CPU", "%", gs...))
	}
	var ns []pluginsdk.SeriesRef
	for _, n := range v.Data.PVE.Nodes {
		if n.Online && len(ns) < pluginsdk.MaxSeriesPerChart {
			ns = append(ns, pluginsdk.Series("node."+idPart(n.Name)+".cpu_pct", n.Name))
		}
	}
	if len(ns) > 0 {
		out = append(out, pluginsdk.Timeseries("Node CPU", "%", ns...))
	}
	return out
}

func backupWidgets(v *view) []pluginsdk.Widget {
	p := &v.Data.PBS
	if !p.Configured {
		return nil
	}
	var out []pluginsdk.Widget
	if len(p.Datastores) > 0 {
		rows := make([][]string, 0, len(p.Datastores))
		for _, d := range p.Datastores {
			if d.Unavailable {
				rows = append(rows, []string{d.Name, "-", "-", "unavailable: " + trunc(d.Reason(), 120)})
				continue
			}
			rows = append(rows, []string{d.Name, bytesText(d.Used), bytesText(d.Total), pctText(d.UsedPct)})
		}
		out = append(out, pluginsdk.Table("Backup datastores", []string{"Datastore", "Used", "Total", "Used %"}, rows))
	}
	if len(p.Snaps) > 0 {
		snaps := append([]Snap(nil), p.Snaps...)
		sort.SliceStable(snaps, func(i, j int) bool { return snaps[i].Time > snaps[j].Time })
		if len(snaps) > recentBackups {
			snaps = snaps[:recentBackups]
		}
		rows := make([][]string, 0, len(snaps))
		for _, s := range snaps {
			ver := s.Verify
			if ver == "" {
				ver = "-"
			}
			rows = append(rows, []string{whenText(s.Time) + " UTC", s.Store, groupLabel(s.NS, s.Type, s.ID), s.Comment, bytesText(s.Size), ver})
		}
		out = append(out, pluginsdk.Table("Recent backups", []string{"When", "Datastore", "Guest", "Name", "Size", "Verified"}, rows))
	}
	failed := failedBackups(p, v.Now, v.maxAge())
	var ft []BackupTask
	for _, ts := range failed {
		ft = append(ft, ts...)
	}
	if len(ft) > 0 {
		sort.SliceStable(ft, func(i, j int) bool { return ft[i].Start > ft[j].Start })
		if len(ft) > maxFailedRows {
			ft = ft[:maxFailedRows]
		}
		rows := make([][]string, 0, len(ft))
		for _, t := range ft {
			who := groupLabel(t.NS, t.Type, t.ID)
			if t.ID == "" {
				who = "-"
			}
			rows = append(rows, []string{whenText(t.Start) + " UTC", t.Store, who, trunc(t.Status, 160)})
		}
		out = append(out, pluginsdk.Table("Failed backup tasks", []string{"When", "Datastore", "Guest", "Error"}, rows))
	}
	return out
}

func (v *view) maxAge() time.Duration {
	if v.MaxAge <= 0 {
		return defaultMaxAge
	}
	return v.MaxAge
}

// clusterPage renders the nav page.
func clusterPage(v *view) []pluginsdk.Widget {
	if h := hint(v); h != nil {
		return h
	}
	d := v.Data
	var extra []string
	guests := sortedGuests(d.PVE.Guests)
	if len(guests) > maxGuestRows {
		extra = append(extra, fmt.Sprintf("Showing %d of %d guests, running and busiest first.", maxGuestRows, len(guests)))
		guests = guests[:maxGuestRows]
	}
	var out []pluginsdk.Widget
	if n := v.notes(extra...); len(n) > 0 {
		out = append(out, pluginsdk.Text("Notes", strings.Join(n, "\n")))
	}
	if d.PVE.Configured {
		if len(d.PVE.Nodes) > 0 {
			out = append(out, nodeStatus(d.PVE.Nodes))
		}
		if len(guests) > 0 {
			out = append(out, pluginsdk.Table("Guests", []string{"VMID", "Name", "Type", "Node", "Status", "CPU", "Memory", "Uptime"}, guestRows(guests)))
		}
		out = append(out, cpuCharts(v)...)
		if len(d.PVE.Storage) > 0 {
			out = append(out, storageTable(d.PVE.Storage))
		}
	}
	return append(out, backupWidgets(v)...)
}

func tone(p float64) string {
	switch {
	case p >= criticalFullPct:
		return "crit"
	case p >= 90:
		return "warn"
	}
	return "ok"
}

// overviewPanel renders the dashboard panel.
func overviewPanel(v *view) []pluginsdk.Widget {
	if h := hint(v); h != nil {
		return h
	}
	d := v.Data
	var out []pluginsdk.Widget
	if d.PVE.Configured {
		running := 0
		for _, g := range d.PVE.Guests {
			if g.Status == "running" {
				running++
			}
		}
		online := 0
		for _, n := range d.PVE.Nodes {
			if n.Online {
				online++
			}
		}
		nodeTone := "ok"
		if online < len(d.PVE.Nodes) {
			nodeTone = "crit"
		}
		out = append(out,
			pluginsdk.Stat("Guests running", fmt.Sprintf("%d of %d", running, len(d.PVE.Guests)), ""),
			pluginsdk.StatTone(pluginsdk.Stat("Nodes online", fmt.Sprintf("%d of %d", online, len(d.PVE.Nodes)), ""), nodeTone))
		full, any := 0.0, false
		for _, s := range d.PVE.Storage {
			if s.Active {
				any = true
				if s.UsedPct > full {
					full = s.UsedPct
				}
			}
		}
		if any {
			out = append(out, pluginsdk.StatTone(pluginsdk.Stat("Fullest storage", fmt.Sprintf("%.0f%%", full), ""), tone(full)))
		}
	}
	if d.PBS.Configured {
		failed := len(failedBackups(&d.PBS, v.Now, v.maxAge()))
		stale := len(staleBackups(d, v.Now, v.maxAge()))
		bt := "ok"
		switch {
		case failed > 0:
			bt = "crit"
		case stale > 0:
			bt = "warn"
		}
		out = append(out, pluginsdk.StatTone(pluginsdk.Stat("Backup problems", strconv.Itoa(failed+stale), ""), bt))
	}
	return out
}
