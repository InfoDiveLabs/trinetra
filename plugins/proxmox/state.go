package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxGuestSeries   = 40
	maxNodeSeries    = 16
	maxStorageSeries = 40
	criticalFullPct  = 97
)

// Data is the latest poll of both APIs.
type Data struct {
	At  time.Time
	PVE PVEData
	PBS PBSData
}

type limits struct {
	GuestsTotal, GuestsShown   int
	NodesTotal, NodesShown     int
	StorageTotal, StorageShown int
}

func idPart(s string) string {
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			b[i] = '_'
		}
	}
	if len(b) > 32 {
		b = b[:32]
	}
	return string(b)
}

// selector keeps the set of guests that get series stable, so the host's per-plugin series limit is not eaten by CPU churn.
type selector struct{ chosen map[string]bool }

func (s *selector) pick(guests []Guest, watch map[string]bool) ([]Guest, limits) {
	if s.chosen == nil {
		s.chosen = map[string]bool{}
	}
	byID := make(map[string]Guest, len(guests))
	for _, g := range guests {
		byID[g.VMID] = g
	}
	for id := range s.chosen {
		if _, ok := byID[id]; !ok {
			delete(s.chosen, id)
		}
	}
	for id := range watch {
		if _, ok := byID[id]; ok && !s.chosen[id] {
			if len(s.chosen) >= maxGuestSeries {
				s.evictOne(byID, watch)
			}
			if len(s.chosen) < maxGuestSeries {
				s.chosen[id] = true
			}
		}
	}
	if len(s.chosen) < maxGuestSeries {
		rest := make([]Guest, 0, len(guests))
		for _, g := range guests {
			if !s.chosen[g.VMID] {
				rest = append(rest, g)
			}
		}
		sort.SliceStable(rest, func(i, j int) bool { return rest[i].CPUPct > rest[j].CPUPct })
		for _, g := range rest {
			if len(s.chosen) >= maxGuestSeries {
				break
			}
			s.chosen[g.VMID] = true
		}
	}
	picked := make([]Guest, 0, len(s.chosen))
	for _, g := range guests {
		if s.chosen[g.VMID] {
			picked = append(picked, g)
		}
	}
	return picked, limits{GuestsTotal: len(guests), GuestsShown: len(picked)}
}

func (s *selector) evictOne(byID map[string]Guest, watch map[string]bool) {
	victim, low := "", 0.0
	for id := range s.chosen {
		if watch[id] {
			continue
		}
		if c := byID[id].CPUPct; victim == "" || c < low {
			victim, low = id, c
		}
	}
	if victim != "" {
		delete(s.chosen, victim)
	}
}

func buildSeries(d *PVEData, picked []Guest, lim limits) (map[string]float64, limits) {
	m := map[string]float64{}
	for _, g := range picked {
		p := "vm." + idPart(g.VMID) + "."
		if g.Status == "running" {
			m[p+"up"] = 1
			m[p+"cpu_pct"] = g.CPUPct
			m[p+"mem_pct"] = g.MemPct
		} else {
			m[p+"up"] = 0
		}
	}
	nodes := append([]Node(nil), d.Nodes...)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	lim.NodesTotal, lim.NodesShown = len(nodes), 0
	for _, n := range nodes {
		if lim.NodesShown >= maxNodeSeries {
			break
		}
		lim.NodesShown++
		if n.Online {
			p := "node." + idPart(n.Name) + "."
			m[p+"cpu_pct"] = n.CPUPct
			m[p+"mem_pct"] = n.MemPct
		}
	}
	sts := append([]Storage(nil), d.Storage...)
	sort.Slice(sts, func(i, j int) bool {
		if sts[i].Node != sts[j].Node {
			return sts[i].Node < sts[j].Node
		}
		return sts[i].ID < sts[j].ID
	})
	lim.StorageTotal, lim.StorageShown = len(sts), 0
	for _, s := range sts {
		if lim.StorageShown >= maxStorageSeries {
			break
		}
		lim.StorageShown++
		if s.Active {
			m["storage."+idPart(s.Node)+"."+idPart(s.ID)+".used_pct"] = s.UsedPct
		}
	}
	return m, lim
}

// Op is an alert call the engine wants made.
type Op struct {
	Resolve  bool
	Key      string
	Severity string
	Title    string
	Body     string
	prev     string
}

type alertOpts struct {
	watch   map[string]bool
	fullPct float64
	maxAge  time.Duration
	now     time.Time
}

type engine struct {
	active map[string]string
	seen   map[string]bool
}

func newEngine() *engine { return &engine{active: map[string]string{}, seen: map[string]bool{}} }

const (
	catVM = iota
	catNode
	catStorage
	catPBS
	catFailed
	catStale
	catUnknown
)

func catOf(key string) int {
	switch {
	case strings.HasPrefix(key, "vm."):
		return catVM
	case strings.HasPrefix(key, "node."):
		return catNode
	case strings.HasPrefix(key, "storage."):
		return catStorage
	case strings.HasPrefix(key, "pbs."):
		return catPBS
	case strings.HasSuffix(key, ".failed"):
		return catFailed
	case strings.HasSuffix(key, ".stale"):
		return catStale
	}
	return catUnknown
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func guestLabel(g Guest) string {
	if g.Name == "" {
		return g.VMID
	}
	return trunc(g.Name, 40) + " (" + g.VMID + ")"
}

type staleGroup struct {
	Key, Name, Kind string
	Last            int64
}

// groupKey identifies a backup group; an empty ns is the root namespace.
func groupKey(ns, typ, id string) string { return ns + "/" + typ + "/" + id }

// groupLabel is groupKey without the leading slash of the root namespace.
func groupLabel(ns, typ, id string) string { return strings.TrimPrefix(groupKey(ns, typ, id), "/") }

type groupID struct{ NS, Type, ID string }

func latestByGroup(snaps []Snap) map[groupID]int64 {
	m := map[groupID]int64{}
	for _, s := range snaps {
		if k := (groupID{s.NS, s.Type, s.ID}); s.Time > m[k] {
			m[k] = s.Time
		}
	}
	return m
}

func failedBackups(p *PBSData, now time.Time, maxAge time.Duration) map[string][]BackupTask {
	latest := map[string]int64{}
	for _, s := range p.Snaps {
		if k := s.Store + "|" + groupKey(s.NS, s.Type, s.ID); s.Time > latest[k] {
			latest[k] = s.Time
		}
	}
	out := map[string][]BackupTask{}
	cutoff := now.Add(-maxAge).Unix()
	for _, t := range p.Tasks {
		if !t.Failed() || t.Store == "" || t.Start < cutoff {
			continue
		}
		if t.ID != "" && latest[t.Store+"|"+groupKey(t.NS, t.Type, t.ID)] > t.Start {
			continue
		}
		out[t.Store] = append(out[t.Store], t)
	}
	return out
}

func staleBackups(d *Data, now time.Time, maxAge time.Duration) []staleGroup {
	known := map[string]Guest{}
	filter := d.PVE.Configured && d.PVE.GuestsErr == nil
	for _, g := range d.PVE.Guests {
		known[g.VMID] = g
	}
	names := map[groupID]string{}
	for _, s := range d.PBS.Snaps {
		if s.Comment != "" {
			names[groupID{s.NS, s.Type, s.ID}] = s.Comment
		}
	}
	var out []staleGroup
	for k, last := range latestByGroup(d.PBS.Snaps) {
		label := groupLabel(k.NS, k.Type, k.ID)
		sg := staleGroup{Last: last, Kind: k.Type, Name: names[k]}
		prefix := ""
		if k.NS != "" {
			prefix = idPart(k.NS) + "."
		}
		switch k.Type {
		case "vm", "ct":
			g, ok := known[k.ID]
			if filter && !ok {
				continue
			}
			if ok && g.Name != "" {
				sg.Name = g.Name
			}
			sg.Key = "backup." + prefix + idPart(k.ID) + ".stale"
		default:
			sg.Key = "backup." + prefix + idPart(k.Type+"-"+k.ID) + ".stale"
		}
		if sg.Name == "" {
			sg.Name = label
		}
		if now.Sub(time.Unix(last, 0)) > maxAge {
			sg.Name = trunc(sg.Name, 40) + " (" + label + ")"
			out = append(out, sg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (e *engine) evaluate(d *Data, o alertOpts) []Op {
	pve, pbs := &d.PVE, &d.PBS
	ok := [catUnknown]bool{}
	guestsOK := !pve.Configured || pve.GuestsErr == nil
	nodesOK := !pve.Configured || pve.NodesErr == nil
	storageOK := !pve.Configured || pve.StorageErr == nil
	dsOK := !pbs.Configured || (pbs.DSErr == nil && pbs.SnapErr == nil)
	ok[catVM], ok[catNode], ok[catStorage] = guestsOK, nodesOK, storageOK
	ok[catPBS] = !pbs.Configured || pbs.DSErr == nil
	ok[catFailed] = dsOK && (!pbs.Configured || pbs.TaskErr == nil)
	ok[catStale] = dsOK

	want := map[string]Op{}
	add := func(op Op) { want[op.Key] = op }

	if guestsOK {
		live := map[string]bool{}
		for _, g := range pve.Guests {
			live[g.VMID] = true
			if g.Status == "running" {
				e.seen[g.VMID] = true
			}
		}
		for id := range e.seen {
			if !live[id] {
				delete(e.seen, id)
			}
		}
	}
	offline := map[string]bool{}
	if nodesOK {
		for _, n := range pve.Nodes {
			if !n.Online {
				offline[n.Name] = true
				add(Op{Key: "node." + idPart(n.Name) + ".offline", Severity: "critical",
					Title: "Node " + trunc(n.Name, 40) + " is offline",
					Body:  fmt.Sprintf("Proxmox node %s reports status %q.", n.Name, n.Status)})
			}
		}
	}
	if guestsOK {
		for _, g := range pve.Guests {
			if g.Status != "stopped" || !e.seen[g.VMID] || offline[g.Node] || (len(o.watch) > 0 && !o.watch[g.VMID]) {
				continue
			}
			add(Op{Key: "vm." + idPart(g.VMID) + ".down", Severity: "critical",
				Title: guestLabel(g) + " stopped",
				Body:  fmt.Sprintf("Guest %s (%s on node %s) was running and is now stopped.", g.VMID, g.Type, g.Node)})
		}
	}
	if storageOK {
		for _, s := range pve.Storage {
			if !s.Active || s.UsedPct < o.fullPct {
				continue
			}
			key, where := "storage."+idPart(s.ID)+".full", ""
			if !s.Shared {
				key, where = "storage."+idPart(s.Node)+"."+idPart(s.ID)+".full", " on "+s.Node
			}
			sev := "warning"
			if s.UsedPct >= criticalFullPct && s.UsedPct >= o.fullPct {
				sev = "critical"
			}
			add(Op{Key: key, Severity: sev, Title: fmt.Sprintf("Storage %s%s is %.0f%% full", trunc(s.ID, 40), where, s.UsedPct),
				Body: fmt.Sprintf("%s of %s used.", bytesText(s.Used), bytesText(s.Total))})
		}
	}
	if ok[catPBS] {
		for _, ds := range pbs.Datastores {
			if ds.Unavailable {
				add(Op{Key: "pbs." + idPart(ds.Name) + ".unavailable", Severity: "warning",
					Title: "Datastore " + trunc(ds.Name, 40) + " is unavailable",
					Body:  fmt.Sprintf("Proxmox Backup Server reports datastore %s as unavailable: %s.", ds.Name, trunc(ds.Reason(), 300))})
			}
		}
	}
	if ok[catFailed] {
		for store, ts := range failedBackups(pbs, o.now, o.maxAge) {
			var lines []string
			for i, t := range ts {
				if i == 5 {
					lines = append(lines, fmt.Sprintf("and %d more", len(ts)-5))
					break
				}
				who := groupLabel(t.NS, t.Type, t.ID)
				if t.ID == "" {
					who = "unknown guest"
				}
				lines = append(lines, fmt.Sprintf("%s at %s: %s", who, time.Unix(t.Start, 0).UTC().Format("2006-01-02 15:04 UTC"), trunc(t.Status, 120)))
			}
			add(Op{Key: "backup." + idPart(store) + ".failed", Severity: "warning",
				Title: fmt.Sprintf("%d failed backups on datastore %s", len(ts), trunc(store, 40)),
				Body:  strings.Join(lines, "\n")})
		}
	}
	if ok[catStale] && pbs.Configured {
		for _, sg := range staleBackups(d, o.now, o.maxAge) {
			age := o.now.Sub(time.Unix(sg.Last, 0)).Seconds()
			add(Op{Key: sg.Key, Severity: "warning", Title: "Backup of " + sg.Name + " is stale",
				Body: fmt.Sprintf("The last backup of %s was %s ago; the limit is %s.", sg.Name, ageText(age), ageText(o.maxAge.Seconds()))})
		}
	}

	var ops []Op
	for key, sev := range e.active {
		if c := catOf(key); c < catUnknown && ok[c] {
			if _, still := want[key]; !still {
				ops = append(ops, Op{Resolve: true, Key: key, Body: "No longer applies.", prev: sev})
			}
		}
	}
	for key, op := range want {
		if e.active[key] != op.Severity {
			op.prev = e.active[key]
			ops = append(ops, op)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Key < ops[j].Key })
	for _, op := range ops {
		if op.Resolve {
			delete(e.active, op.Key)
		} else {
			e.active[op.Key] = op.Severity
		}
	}
	return ops
}

func (e *engine) revert(op Op) {
	if op.prev == "" {
		delete(e.active, op.Key)
		return
	}
	e.active[op.Key] = op.prev
}

func ageText(secs float64) string {
	if secs < 0 {
		secs = 0
	}
	m := int64(secs / 60)
	h, d := m/60, m/1440
	switch {
	case d > 0:
		return strconv.FormatInt(d, 10) + "d " + strconv.FormatInt(h%24, 10) + "h"
	case h > 0:
		return strconv.FormatInt(h, 10) + "h " + strconv.FormatInt(m%60, 10) + "m"
	}
	return strconv.FormatInt(m, 10) + "m"
}
