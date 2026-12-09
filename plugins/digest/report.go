package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

// MaxReport is the largest report body in bytes.
const MaxReport = 4096

const (
	kindFire    = "fire"
	kindRecover = "recover"
	nodePrefix  = "fleet:node:"
	nodeSuffix  = ":down"
	topKeys     = 5
)

// DiskChange is how one mount's usage moved over the period.
type DiskChange struct {
	Mount    string
	From, To float64
}

// Input is everything a report is built from.
type Input struct {
	Start, End time.Time
	Loc        *time.Location
	Label      string
	Hist       []pluginsdk.AlertRecord
	HistCapped bool
	DataFrom   time.Time
	Nodes      []pluginsdk.NodeSummary
	Disks      []DiskChange
}

// Incident is one alert key's firing span, clipped to the report period.
type Incident struct {
	Key      string
	Severity string
	From, To int64
	Open     bool
	Before   bool
}

// PairIncidents pairs fire and recover records by key. A recover with no fire started before the
// period and is clipped to its start; a fire with no recover is still open and runs to end.
func PairIncidents(recs []pluginsdk.AlertRecord, start, end int64) []Incident {
	sorted := make([]pluginsdk.AlertRecord, 0, len(recs))
	for _, r := range recs {
		if (r.Kind == kindFire || r.Kind == kindRecover) && r.Time <= end {
			sorted = append(sorted, r)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Time < sorted[j].Time })

	type open struct {
		at  int64
		sev string
	}
	cur := map[string]open{}
	var out []Incident
	add := func(key, sev string, from, to int64, isOpen bool) {
		before := from < start
		if before {
			from = start
		}
		if to < from {
			return
		}
		out = append(out, Incident{Key: key, Severity: sev, From: from, To: to, Open: isOpen, Before: before})
	}
	for _, r := range sorted {
		o, isOpen := cur[r.Key]
		switch r.Kind {
		case kindFire:
			if !isOpen {
				cur[r.Key] = open{r.Time, r.Severity}
			}
		case kindRecover:
			if isOpen {
				add(r.Key, o.sev, o.at, r.Time, false)
				delete(cur, r.Key)
			} else {
				add(r.Key, r.Severity, start, r.Time, false)
			}
		}
	}
	for key, o := range cur {
		add(key, o.sev, o.at, end, true)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].Key < out[j].Key
	})
	return out
}

type span struct{ from, to int64 }

func unionSeconds(spans []span) int64 {
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var total, curTo int64
	var started bool
	var curFrom int64
	for _, s := range spans {
		switch {
		case !started:
			curFrom, curTo, started = s.from, s.to, true
		case s.from <= curTo:
			curTo = max(curTo, s.to)
		default:
			total += curTo - curFrom
			curFrom, curTo = s.from, s.to
		}
	}
	if started {
		total += curTo - curFrom
	}
	return total
}

func nodeOf(key string) (string, bool) {
	if strings.HasPrefix(key, nodePrefix) && strings.HasSuffix(key, nodeSuffix) {
		return strings.TrimSuffix(strings.TrimPrefix(key, nodePrefix), nodeSuffix), true
	}
	return "", false
}

func fmtDur(sec int64) string {
	d := time.Duration(sec) * time.Second
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

type section struct{ name, text string }

// Build renders the plain-text report, at most MaxReport bytes.
func Build(in Input) string {
	start, end := in.Start.Unix(), in.End.Unix()
	inc := PairIncidents(in.Hist, start, end)
	avStart := start
	if f := in.DataFrom.Unix(); !in.DataFrom.IsZero() && f > start && f < end {
		avStart = f
	}
	return join([]section{
		{"Period", periodText(in)},
		{"Availability", availabilityText(in, PairIncidents(in.Hist, avStart, end), avStart, start, end)},
		{"Alert counts", countText(in, start, end)},
		{"Noisiest alerts", noisyText(in, start, end)},
		{"Longest incident", longestText(inc)},
		{"Disk growth", diskText(in.Disks)},
		{"Containers", containerText(in, start, end)},
	}, MaxReport)
}

func periodText(in Input) string {
	const f = "2 Jan 2006 15:04"
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	s := fmt.Sprintf("Trinetra %s report\n%s to %s\n", in.Label, in.Start.In(loc).Format(f), in.End.In(loc).Format(f+" MST"))
	if in.HistCapped {
		s += "Note: the alert history was cut off at its size limit, so the oldest alerts of the period are missing.\n"
	}
	return s
}

func availabilityText(in Input, inc []Incident, start, periodStart, end int64) string {
	total := end - start
	byNode := map[string][]span{}
	var local []span
	for _, i := range inc {
		if i.Severity != "critical" {
			continue
		}
		if id, ok := nodeOf(i.Key); ok {
			byNode[id] = append(byNode[id], span{i.From, i.To})
		} else {
			local = append(local, span{i.From, i.To})
		}
	}
	pct := func(s []span) string {
		if total <= 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.2f%%", 100*float64(total-unionSeconds(s))/float64(total))
	}
	var b strings.Builder
	if start > periodStart {
		loc := in.Loc
		if loc == nil {
			loc = time.UTC
		}
		fmt.Fprintf(&b, "Availability since %s (when this host started recording; share of that time with no critical alert open):\n", time.Unix(start, 0).In(loc).Format("2 Jan 15:04 MST"))
	} else {
		b.WriteString("Availability (share of the period with no critical alert open):\n")
	}
	if len(in.Nodes) <= 1 {
		fmt.Fprintf(&b, "  This host: %s\n", pct(local))
		return b.String()
	}
	nodes := append([]pluginsdk.NodeSummary(nil), in.Nodes...)
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].Self != nodes[j].Self {
			return nodes[i].Self
		}
		return nodes[i].Name < nodes[j].Name
	})
	for _, n := range nodes {
		name := n.Name
		if name == "" {
			name = n.ID
		}
		if n.Self {
			fmt.Fprintf(&b, "  %s: %s\n", name, pct(local))
		} else {
			fmt.Fprintf(&b, "  %s: %s\n", name, pct(byNode[n.ID]))
		}
	}
	return b.String()
}

func fires(in Input, start, end int64) []pluginsdk.AlertRecord {
	var out []pluginsdk.AlertRecord
	for _, r := range in.Hist {
		if r.Kind == kindFire && r.Time >= start && r.Time <= end {
			out = append(out, r)
		}
	}
	return out
}

func countText(in Input, start, end int64) string {
	f := fires(in, start, end)
	by := map[string]int{}
	for _, r := range f {
		by[r.Severity]++
	}
	var parts []string
	for _, sev := range []string{"critical", "warning", "info"} {
		if by[sev] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", by[sev], sev))
			delete(by, sev)
		}
	}
	var rest []string
	for sev, n := range by {
		rest = append(rest, fmt.Sprintf("%d %s", n, sev))
	}
	sort.Strings(rest)
	parts = append(parts, rest...)
	if len(parts) == 0 {
		return "Alerts fired: 0\n"
	}
	return fmt.Sprintf("Alerts fired: %d (%s)\n", len(f), strings.Join(parts, ", "))
}

type kc struct {
	key string
	n   int
}

func ranked(counts map[string]int, limit int) []kc {
	out := make([]kc, 0, len(counts))
	for k, n := range counts {
		out = append(out, kc{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].n != out[j].n {
			return out[i].n > out[j].n
		}
		return out[i].key < out[j].key
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func plural(n int, one string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}

func noisyText(in Input, start, end int64) string {
	counts := map[string]int{}
	for _, r := range fires(in, start, end) {
		counts[r.Key]++
	}
	top := ranked(counts, topKeys)
	if len(top) == 0 {
		return "Noisiest alerts: none\n"
	}
	var b strings.Builder
	b.WriteString("Noisiest alerts:\n")
	for _, k := range top {
		fmt.Fprintf(&b, "  %s: %s\n", k.key, plural(k.n, "fire"))
	}
	return b.String()
}

func longestText(inc []Incident) string {
	if len(inc) == 0 {
		return "Longest incident: none\n"
	}
	best := inc[0]
	for _, i := range inc[1:] {
		if d, bd := i.To-i.From, best.To-best.From; d > bd || (d == bd && i.Key < best.Key) {
			best = i
		}
	}
	s := fmt.Sprintf("Longest incident: %s (%s), %s", best.Key, best.Severity, fmtDur(best.To-best.From))
	if best.Before {
		s += ", started before the period"
	}
	if best.Open {
		s += ", still open at the end of the period"
	}
	return s + "\n"
}

func diskText(disks []DiskChange) string {
	if len(disks) == 0 {
		return "Disk growth: no data\n"
	}
	var b strings.Builder
	b.WriteString("Disk growth (usage over the period):\n")
	for _, d := range disks {
		fmt.Fprintf(&b, "  %s: %.1f%% to %.1f%% (%+.1f points)\n", d.Mount, d.From, d.To, d.To-d.From)
	}
	return b.String()
}

func containerText(in Input, start, end int64) string {
	counts := map[string]int{}
	for _, r := range fires(in, start, end) {
		if name, ok := strings.CutPrefix(r.Key, "docker:"); ok {
			counts[name]++
		}
	}
	top := ranked(counts, topKeys)
	if len(top) == 0 {
		return "Containers that went down: none\n"
	}
	var b strings.Builder
	b.WriteString("Containers that went down (from alert history; restart counts are not available to plugins):\n")
	for _, k := range top {
		fmt.Fprintf(&b, "  %s: %s\n", k.key, plural(k.n, "down event"))
	}
	return b.String()
}

// join concatenates sections within limit bytes, dropping whole sections from the end first and
// then cutting the first one, and says what was trimmed.
func join(secs []section, limit int) string {
	size := func(s []section) int {
		n := 0
		for _, x := range s {
			n += len(x.text)
		}
		return n
	}
	keep := secs
	var dropped []string
	for len(keep) > 1 && size(keep)+noteLen(dropped, keep) > limit {
		dropped = append([]string{keep[len(keep)-1].name}, dropped...)
		keep = keep[:len(keep)-1]
	}
	if len(dropped) == 0 && size(keep) <= limit {
		var b strings.Builder
		for _, x := range keep {
			b.WriteString(x.text)
		}
		return b.String()
	}
	var b strings.Builder
	for _, x := range keep {
		b.WriteString(x.text)
	}
	body, names := b.String(), dropped
	note := "Trimmed to fit: " + strings.Join(names, ", ")
	if len(keep) == 1 && len(body)+len(note)+1 > limit {
		names = append([]string{keep[0].name + " (cut)"}, dropped...)
		note = "Trimmed to fit: " + strings.Join(names, ", ")
		room := limit - len(note) - 1
		if room < 0 {
			room = 0
		}
		if len(body) > room {
			body = body[:room]
			if i := strings.LastIndexByte(body, '\n'); i >= 0 {
				body = body[:i+1]
			}
		}
	}
	return body + note
}

func noteLen(dropped []string, keep []section) int {
	n := len("Trimmed to fit: ") + 2
	for _, d := range dropped {
		n += len(d) + 2
	}
	if len(keep) == 1 {
		n += len(keep[0].name) + len(" (cut)") + 2
	}
	return n
}
