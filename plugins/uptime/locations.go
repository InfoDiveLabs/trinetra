package main

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const (
	pluginID              = "uptime"
	maxLocationNodes      = 50
	locationEvery         = 60 * time.Second
	locationWindow        = 10 * time.Minute
	locationStale         = 15 * time.Minute
	locationReadsPerCycle = 400
	locationWorkers       = 4
	resRaw                = 0

	locUp      = "up"
	locDown    = "down"
	locUnknown = "unknown"
)

type locNode struct {
	ID   string
	Name string
	Self bool
}

type locCell struct {
	state  string
	readAt time.Time
}

// Locations caches per-node results of every check, read from the fleet's replicated history.
type Locations struct {
	mu     sync.Mutex
	active bool
	nodes  []locNode
	cells  map[string]map[string]locCell
	cursor int
	reads  int
}

// NewLocations returns an empty cache.
func NewLocations() *Locations { return &Locations{cells: map[string]map[string]locCell{}} }

func (l *Locations) lastReads() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// snapshot returns the columns (nodes with at least one reporting cell) and the cell states, or nothing when fewer than two locations report.
func (l *Locations) snapshot(now time.Time) ([]locNode, map[string]map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return nil, nil
	}
	states := map[string]map[string]string{}
	reporting := map[string]bool{}
	for check, byNode := range l.cells {
		m := map[string]string{}
		for _, n := range l.nodes {
			c, ok := byNode[n.ID]
			s := locUnknown
			if ok && now.Sub(c.readAt) <= locationStale {
				s = c.state
			}
			m[n.ID] = s
			if s != locUnknown {
				reporting[n.ID] = true
			}
		}
		states[check] = m
	}
	var cols []locNode
	for _, n := range l.nodes {
		if reporting[n.ID] {
			cols = append(cols, n)
		}
	}
	return cols, states
}

func (l *Locations) reset() {
	l.mu.Lock()
	l.active, l.nodes, l.cells, l.cursor, l.reads = false, nil, map[string]map[string]locCell{}, 0, 0
	l.mu.Unlock()
}

func cellFor(pts []pluginsdk.SeriesPoint, err error, now time.Time, window time.Duration) string {
	if err != nil || len(pts) == 0 {
		return locUnknown
	}
	last := pts[0]
	for _, p := range pts[1:] {
		if p.TS >= last.TS {
			last = p
		}
	}
	if now.Sub(time.Unix(last.TS, 0)) > window {
		return locUnknown
	}
	if last.Avg >= 0.5 {
		return locUp
	}
	return locDown
}

func checkWindow(c Check) time.Duration {
	if w := 3 * c.Interval; w > locationWindow {
		return w
	}
	return locationWindow
}

func fleetNodes(all []pluginsdk.NodeSummary) []locNode {
	var self []locNode
	var rest []locNode
	for _, n := range all {
		if n.Revoked {
			continue
		}
		name := n.Name
		if name == "" {
			name = n.ID
		}
		if n.Self {
			self = append(self, locNode{ID: n.ID, Name: name, Self: true})
		} else {
			rest = append(rest, locNode{ID: n.ID, Name: name})
		}
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Name < rest[j].Name })
	out := append(self, rest...)
	if len(out) > maxLocationNodes {
		out = out[:maxLocationNodes]
	}
	return out
}

// refreshLocations reads the next slice of (check, node) pairs and re-evaluates the everywhere alerts.
// Without fleet.read, on a non-master or on a fleet of one it clears the view and resolves its alerts.
func (a *app) refreshLocations() {
	a.locMu.Lock()
	defer a.locMu.Unlock()
	now := a.now()
	all, err := a.p.FleetNodes()
	nodes := fleetNodes(all)
	if err != nil || len(nodes) < 2 {
		a.locations.reset()
		a.send(a.rules.ResolveEverywhere("fleet view unavailable"))
		return
	}
	checks, _ := a.store.Snapshot()

	l := a.locations
	l.mu.Lock()
	l.active, l.nodes = true, nodes
	liveNode := map[string]bool{}
	for _, n := range nodes {
		liveNode[n.ID] = true
	}
	liveCheck := map[string]bool{}
	for _, c := range checks {
		liveCheck[c.Name] = true
	}
	for name, byNode := range l.cells {
		if !liveCheck[name] {
			delete(l.cells, name)
			continue
		}
		for id := range byNode {
			if !liveNode[id] {
				delete(byNode, id)
			}
		}
	}
	total := len(checks) * len(nodes)
	n := min(total, locationReadsPerCycle)
	start := 0
	if total > 0 {
		start = l.cursor % total
	}
	l.cursor = (start + n) % max(total, 1)
	l.reads = n
	l.mu.Unlock()

	type job struct {
		c Check
		n locNode
	}
	jobs := make([]job, 0, n)
	for i := 0; i < n; i++ {
		idx := (start + i) % total
		jobs = append(jobs, job{checks[idx/len(nodes)], nodes[idx%len(nodes)]})
	}
	sem := make(chan struct{}, locationWorkers)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			metric := "plugin." + pluginID + "." + seriesNames(j.c)[0]
			from, to := now.Add(-checkWindow(j.c)).Unix(), now.Unix()
			var pts []pluginsdk.SeriesPoint
			var err error
			if j.n.Self {
				pts, err = a.p.Series(metric, from, to, resRaw)
			} else {
				pts, err = a.p.NodeSeries(j.n.ID, metric, from, to, resRaw)
			}
			cell := locCell{state: cellFor(pts, err, now, checkWindow(j.c)), readAt: now}
			l.mu.Lock()
			if l.cells[j.c.Name] == nil {
				l.cells[j.c.Name] = map[string]locCell{}
			}
			l.cells[j.c.Name][j.n.ID] = cell
			l.mu.Unlock()
		}()
	}
	wg.Wait()

	_, states := l.snapshot(now)
	live := map[string]bool{}
	cur, _ := a.store.Snapshot()
	for _, c := range cur {
		live[c.Name] = true
	}
	for _, c := range checks {
		if !live[c.Name] {
			continue
		}
		up, down := 0, 0
		for _, s := range states[c.Name] {
			switch s {
			case locUp:
				up++
			case locDown:
				down++
			}
		}
		a.send(a.rules.Everywhere(c.Name, up, down))
	}
}

func (a *app) locationLoop(ctx context.Context) {
	t := time.NewTimer(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.refreshLocations()
			t.Reset(locationEvery)
		}
	}
}

// LocationTables renders the by-location grids, at most one table's worth of node columns each.
func LocationTables(checks []Check, nodes []locNode, cells map[string]map[string]string) []pluginsdk.Widget {
	if len(nodes) < 2 || len(checks) == 0 {
		return nil
	}
	per := pluginsdk.MaxTableColumns - 1
	var out []pluginsdk.Widget
	for from := 0; from < len(nodes); from += per {
		part := nodes[from:min(from+per, len(nodes))]
		cols := []string{"Check"}
		for _, n := range part {
			cols = append(cols, n.Name)
		}
		rows := make([][]string, 0, len(checks))
		for _, c := range checks {
			row := []string{c.Name}
			for _, n := range part {
				s := cells[c.Name][n.ID]
				if s == "" {
					s = locUnknown
				}
				row = append(row, s)
			}
			rows = append(rows, row)
		}
		out = append(out, pluginsdk.Table("By location", cols, rows))
	}
	return out
}
