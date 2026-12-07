package trinetra

import (
	"fmt"
	"html"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

// viewCtx is everything a Telegram view may draw on; optional fields degrade to a sparser
// view when unset.
type viewCtx struct {
	Snap      Snapshot
	Cfg       *config.Config
	Store     SampleStore
	Mute      *muteState
	Alerts    map[string]ActiveAlert
	UptimeSec int64
}

func (v viewCtx) cfg() *config.Config {
	if v.Cfg == nil {
		return config.Default()
	}
	return v.Cfg
}

func (v viewCtx) now() time.Time {
	if v.Snap.TS > 0 {
		return time.Unix(v.Snap.TS, 0)
	}
	return time.Now()
}

const (
	maxTableRows   = 15
	sparkPoints    = 12
	sparkWindow    = 30 * time.Minute
	maxNameRunes   = 22
	maxAlertsShown = 10
)

func truncName(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func esc(s string) string { return html.EscapeString(s) }

// sparkFor returns a recent-history sparkline for a percentage metric, or "" without data.
func (v viewCtx) sparkFor(metric string) string {
	if v.Store == nil {
		return ""
	}
	now := v.now().Unix()
	pts, err := v.Store.Query(metric, now-int64(sparkWindow.Seconds()), now, ResRaw)
	if err != nil || len(pts) < 2 {
		return ""
	}
	n := sparkPoints
	if len(pts) < n {
		n = len(pts)
	}
	vals := make([]float64, n)
	for i := 0; i < n; i++ {
		lo, hi := i*len(pts)/n, (i+1)*len(pts)/n
		var sum float64
		for _, p := range pts[lo:hi] {
			sum += p.Avg
		}
		vals[i] = sum / float64(hi-lo)
	}
	return sparkline(vals, 0, 100)
}

// resourceRow is one line of the System card.
type resourceRow struct {
	label, value string
	pct          float64
	hasBar       bool
	warn, crit   bool
	spark        string
}

type assessment struct {
	rows                       []resourceRow
	warnN, critN               int
	diskOK, diskWarn, diskCrit int
	diskFailures               []diskFailure
	dockerRunning, dockerTotal int
	dockerDown                 []string
	smartOK                    int
	smartFailed                []string
}

func (v viewCtx) assess() assessment {
	s, c := v.Snap, v.cfg()
	var a assessment
	add := func(r resourceRow) {
		if r.crit {
			a.critN++
		} else if r.warn {
			a.warnN++
		}
		a.rows = append(a.rows, r)
	}
	w, cr := pctSeverity(s.CPU, c.Thresholds.CPUPct)
	add(resourceRow{"CPU", fmt.Sprintf("%.0f%%", s.CPU), s.CPU, true, w, cr, v.sparkFor("cpu")})
	w, cr = pctSeverity(s.MemPct, c.Thresholds.MemPct)
	add(resourceRow{"MEM", fmt.Sprintf("%.0f%%", s.MemPct), s.MemPct, true, w, cr, v.sparkFor("mem")})
	w, cr = pctSeverity(s.SwapPct, c.Thresholds.SwapPct)
	add(resourceRow{"SWAP", fmt.Sprintf("%.0f%%", s.SwapPct), s.SwapPct, true, w, cr, ""})
	nc := float64(runtime.NumCPU())
	if nc < 1 {
		nc = 1
	}
	w, cr = severity(s.Load1, nc, nc*2)
	add(resourceRow{"LOAD", fmt.Sprintf("%.2f", s.Load1), 0, false, w, cr, fmt.Sprintf("%.2f %.2f", s.Load5, s.Load15)})
	if s.TempC > 0 {
		w, cr = pctSeverity(s.TempC, c.Thresholds.TempC)
		add(resourceRow{"TEMP", fmt.Sprintf("%.0f°C", s.TempC), 0, false, w, cr, ""})
	}
	var dw, dc int
	a.diskOK, dw, dc, a.diskFailures = diskSeverityCounts(s, c)
	a.diskWarn, a.diskCrit = dw, dc
	a.warnN += dw
	a.critN += dc
	a.dockerRunning, a.dockerTotal, a.dockerDown = dockerSummary(s.Containers)
	a.critN += len(a.dockerDown)
	a.critN += len(s.FailedUnits)
	a.smartOK, a.smartFailed = smartSummary(s.SmartHealth)
	a.critN += len(a.smartFailed)
	if !s.Online {
		a.critN++
	}
	return a
}

func (a assessment) headline() (dot, text string) {
	switch {
	case a.critN > 0:
		return "🔴", fmt.Sprintf("%d critical", a.critN)
	case a.warnN > 0:
		return "🟡", fmt.Sprintf("%d warning%s", a.warnN, plural(a.warnN))
	default:
		return "🟢", "all clear"
	}
}

func (v viewCtx) header(a assessment) string {
	dot, text := a.headline()
	if n := len(v.Alerts); n > 0 && dot == "🟢" {
		dot, text = "🟡", fmt.Sprintf("%d active alert%s", n, plural(n))
		for _, al := range v.Alerts {
			if al.Critical {
				dot = "🔴"
			}
		}
	}
	return fmt.Sprintf("%s <b>%s</b> · %s", dot, esc(v.cfg().ServerName()), text)
}

func (v viewCtx) systemCard(a assessment) string {
	rows := make([][]string, 0, len(a.rows))
	for _, r := range a.rows {
		bar := ""
		if r.hasBar {
			bar = meterBar(r.pct, meterWidth)
		}
		rows = append(rows, []string{r.label, bar, r.value, r.spark, sevDot(r.warn, r.crit)})
	}
	return cardHeader("🖥", "System") + "\n" + preTable("llrll", rows)
}

func (v viewCtx) healthCard(a assessment) string {
	s := v.Snap
	rows := [][]string{
		{"Disks", fmt.Sprintf("%d/%d ok", a.diskOK, a.diskOK+a.diskWarn+a.diskCrit), sevDot(a.diskWarn > 0, a.diskCrit > 0)},
	}
	if a.dockerTotal > 0 {
		rows = append(rows, []string{"Docker", fmt.Sprintf("%d/%d running", a.dockerRunning, a.dockerTotal), sevDot(false, len(a.dockerDown) > 0)})
	} else {
		rows = append(rows, []string{"Docker", "none", "⚪"})
	}
	rows = append(rows, []string{"Systemd", fmt.Sprintf("%d failed", len(s.FailedUnits)), sevDot(false, len(s.FailedUnits) > 0)})
	if len(s.SmartHealth) > 0 {
		rows = append(rows, []string{"SMART", fmt.Sprintf("%d ok / %d failed", a.smartOK, len(a.smartFailed)), sevDot(false, len(a.smartFailed) > 0)})
	}
	rows = append(rows, []string{"Internet", map[bool]string{true: "up", false: "DOWN"}[s.Online], sevDot(false, !s.Online)})
	return cardHeader("🩺", "Health") + "\n" + preTable("llr", rows)
}

func detailList(title string, items []string) string {
	var b strings.Builder
	b.WriteString(title + "\n")
	for _, it := range capList(items, maxFailureDetailItems) {
		b.WriteString("  " + it + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (v viewCtx) failureDetails(a assessment) []string {
	s := v.Snap
	var out []string
	if len(a.diskFailures) > 0 {
		items := make([]string, len(a.diskFailures))
		for i, f := range a.diskFailures {
			items[i] = fmt.Sprintf("%s %s %.0f%%", sevDot(!f.crit, f.crit), esc(f.mount), f.pct)
		}
		out = append(out, detailList("<b>Disks over threshold</b>", items))
	}
	if len(a.dockerDown) > 0 {
		items := make([]string, len(a.dockerDown))
		for i, n := range a.dockerDown {
			items[i] = fmt.Sprintf("🔴 %s (%s)", esc(n), esc(s.Containers[n]))
		}
		out = append(out, detailList("<b>Containers down</b>", items))
	}
	if len(s.FailedUnits) > 0 {
		items := make([]string, len(s.FailedUnits))
		for i, u := range s.FailedUnits {
			items[i] = "🔴 " + esc(u)
		}
		out = append(out, detailList("<b>Failed units</b>", items))
	}
	if len(a.smartFailed) > 0 {
		items := make([]string, len(a.smartFailed))
		for i, d := range a.smartFailed {
			items[i] = "🔴 " + esc(d)
		}
		out = append(out, detailList("<b>SMART failed</b>", items))
	}
	return out
}

// muteLine is the alert-delivery state footer.
func (v viewCtx) muteLine() string {
	now := v.now()
	if until, on := v.Mute.Until(now); on {
		return fmt.Sprintf("🔕 alerts muted until %s (%s left) · /unmute", until.Format("15:04 MST"), humanSpan(int64(until.Sub(now).Seconds())))
	}
	return "🔔 alerts on"
}

func (v viewCtx) status() string {
	a := v.assess()
	parts := []string{v.header(a), v.systemCard(a), v.healthCard(a)}
	parts = append(parts, v.failureDetails(a)...)
	parts = append(parts, v.muteLine())
	return strings.Join(parts, "\n\n")
}

func (v viewCtx) disks() string {
	disks, detail := v.Snap.Disks, v.Snap.DiskDetail
	if len(disks) == 0 {
		return "no filesystems discovered"
	}
	c := v.cfg()
	mounts := make([]string, 0, len(disks))
	for m := range disks {
		mounts = append(mounts, m)
	}
	sort.Strings(mounts)
	sort.SliceStable(mounts, func(i, j int) bool { return disks[mounts[i]] > disks[mounts[j]] })
	shown := mounts
	if len(shown) > maxTableRows {
		shown = shown[:maxTableRows]
	}
	rows := make([][]string, 0, len(shown))
	for _, m := range shown {
		free := "?"
		if d, ok := detail[m]; ok {
			free = humanBytes(d.FreeBytes) + " free"
		}
		th := c.Thresholds.DiskPct
		if o, has := c.TargetThreshold("disk:" + m); has {
			th = o
		}
		w, cr := pctSeverity(disks[m], th)
		rows = append(rows, []string{truncName(m, maxNameRunes), meterBar(disks[m], 8), fmt.Sprintf("%.0f%%", disks[m]), free, sevDot(w, cr)})
	}
	out := cardHeader("💾", fmt.Sprintf("Disks · %d filesystem%s", len(mounts), plural(len(mounts)))) + "\n" + preTable("llrlr", rows)
	if extra := len(mounts) - len(shown); extra > 0 {
		out += fmt.Sprintf("\n+%d more", extra)
	}
	return out
}

func (v viewCtx) docker() string {
	s := v.Snap
	if len(s.Containers) == 0 {
		return "🐳 docker: no containers (or unavailable)"
	}
	running, total, _ := dockerSummary(s.Containers)
	names := make([]string, 0, len(s.Containers))
	for n := range s.Containers {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := s.Containers[names[i]] == "running", s.Containers[names[j]] == "running"
		if ri != rj {
			return !ri
		}
		return names[i] < names[j]
	})
	shown := names
	if len(shown) > maxTableRows+10 {
		shown = shown[:maxTableRows+10]
	}
	rows := make([][]string, 0, len(shown))
	for _, n := range shown {
		st := s.Containers[n]
		cpu, mem := "", ""
		if cs, ok := s.ContainerStats[n]; ok {
			cpu, mem = fmt.Sprintf("%.1f%%", cs.CPUPct), fmt.Sprintf("%.0fM", cs.MemMiB)
		}
		rows = append(rows, []string{truncName(n, maxNameRunes), st, cpu, mem, sevDot(false, st != "running")})
	}
	out := cardHeader("🐳", fmt.Sprintf("Containers · %d/%d running", running, total)) + "\n" + preTable("llrrr", rows)
	if extra := len(names) - len(shown); extra > 0 {
		out += fmt.Sprintf("\n+%d more", extra)
	}
	return out
}

func (v viewCtx) services() string {
	units := v.Snap.FailedUnits
	if len(units) == 0 {
		return "🟢 systemd: no failed units"
	}
	items := make([]string, len(units))
	for i, u := range units {
		items[i] = "🔴 " + esc(u)
	}
	return cardHeader("⚙️", fmt.Sprintf("Failed units · %d", len(units))) + "\n" + strings.Join(capList(items, maxTableRows), "\n")
}

func humanRate(bps float64) string {
	switch {
	case bps >= 1<<20:
		return fmt.Sprintf("%.1f MB/s", bps/(1<<20))
	case bps >= 1<<10:
		return fmt.Sprintf("%.0f KB/s", bps/(1<<10))
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

func (v viewCtx) network() string {
	s := v.Snap
	state := "up"
	if !s.Online {
		state = "DOWN"
	}
	out := cardHeader("🌐", "Network") + "\n" + sevDot(false, !s.Online) + " internet " + state
	var names []string
	for n := range s.NetRates {
		if n != "lo" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	sort.SliceStable(names, func(i, j int) bool {
		a, b := s.NetRates[names[i]], s.NetRates[names[j]]
		return a.RxBps+a.TxBps > b.RxBps+b.TxBps
	})
	if len(names) > 4 {
		names = names[:4]
	}
	if len(names) > 0 {
		rows := make([][]string, 0, len(names))
		for _, n := range names {
			r := s.NetRates[n]
			rows = append(rows, []string{n, "↓ " + humanRate(r.RxBps), "↑ " + humanRate(r.TxBps)})
		}
		out += "\n" + preTable("lrr", rows)
	}
	return out
}

func (v viewCtx) alerts() string {
	if len(v.Alerts) == 0 {
		return cardHeader("🚨", "Alerts") + "\n🟢 no active alerts"
	}
	keys := make([]string, 0, len(v.Alerts))
	for k := range v.Alerts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sort.SliceStable(keys, func(i, j int) bool {
		a, b := v.Alerts[keys[i]], v.Alerts[keys[j]]
		if a.Critical != b.Critical {
			return a.Critical
		}
		return a.Since < b.Since
	})
	now := v.now().Unix()
	var lines []string
	for _, k := range keys {
		al := v.Alerts[k]
		line := fmt.Sprintf("%s <b>%s</b> · %s", sevDot(!al.Critical, al.Critical), esc(k), humanSpan(maxI64(now-al.Since, 0)))
		if al.Acked {
			line += " · acked"
		}
		if al.Reason != "" {
			line += "\n    <i>" + esc(truncName(al.Reason, 90)) + "</i>"
		}
		lines = append(lines, line)
	}
	shown := lines
	if len(shown) > maxAlertsShown {
		shown = shown[:maxAlertsShown]
	}
	out := cardHeader("🚨", fmt.Sprintf("Alerts · %d active", len(keys))) + "\n" + strings.Join(shown, "\n")
	if extra := len(lines) - len(shown); extra > 0 {
		out += fmt.Sprintf("\n+%d more", extra)
	}
	return out
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func availability(events []DownEvent, from, to int64) (pct float64, down int64, n int) {
	for _, e := range events {
		s, en := e.Start, e.End
		if s < from {
			s = from
		}
		if en > to {
			en = to
		}
		if en > s {
			down += en - s
		}
		n++
	}
	if to <= from {
		return 100, down, n
	}
	pct = 100 * (1 - float64(down)/float64(to-from))
	if pct < 0 {
		pct = 0
	}
	return pct, down, n
}

func (v viewCtx) availabilityCard() string {
	if v.Store == nil {
		return ""
	}
	now := v.now()
	rows := [][]string{}
	for _, w := range []struct {
		label string
		days  int
	}{{"24h", 1}, {"7d", 7}, {"30d", 30}} {
		from := now.AddDate(0, 0, -w.days).Unix()
		evs, err := v.Store.Events(from, now.Unix())
		if err != nil {
			continue
		}
		pct, down, n := availability(evs, from, now.Unix())
		detail := "no downtime"
		if n > 0 {
			detail = fmt.Sprintf("%d event%s · %s", n, plural(n), humanDur(down))
		}
		rows = append(rows, []string{w.label, fmt.Sprintf("%.2f%%", pct), detail})
	}
	if len(rows) == 0 {
		return ""
	}
	return cardHeader("📈", "Availability") + "\n" + preTable("lrl", rows)
}

func (v viewCtx) uptime() string {
	s := v.Snap
	rows := [][]string{}
	if v.UptimeSec > 0 {
		rows = append(rows, []string{"Up", humanSpan(v.UptimeSec)}, []string{"Since", v.now().Add(-time.Duration(v.UptimeSec) * time.Second).Format("2006-01-02 15:04 MST")})
	} else {
		rows = append(rows, []string{"Up", "unknown"})
	}
	rows = append(rows, []string{"Load", fmt.Sprintf("%.2f  %.2f  %.2f", s.Load1, s.Load5, s.Load15)})
	out := cardHeader("⏱", "Uptime") + "\n" + preTable("ll", rows)
	if av := v.availabilityCard(); av != "" {
		out += "\n\n" + av
	}
	return out
}

func (v viewCtx) top() string {
	s := v.Snap
	var sections []string
	procs := append([]ProcInfo(nil), s.Processes.Top...)
	if len(procs) > 0 {
		sort.SliceStable(procs, func(i, j int) bool { return procs[i].CPUPct > procs[j].CPUPct })
		rows := [][]string{}
		for _, p := range procs[:minInt(5, len(procs))] {
			rows = append(rows, []string{truncName(p.Name, maxNameRunes), fmt.Sprintf("%.1f%%", p.CPUPct), fmt.Sprintf("%.0fM", p.MemMiB)})
		}
		sections = append(sections, cardHeader("🔥", "Top by CPU")+"\n"+preTable("lrr", rows))
		sort.SliceStable(procs, func(i, j int) bool { return procs[i].MemMiB > procs[j].MemMiB })
		rows = nil
		for _, p := range procs[:minInt(5, len(procs))] {
			rows = append(rows, []string{truncName(p.Name, maxNameRunes), fmt.Sprintf("%.0fM", p.MemMiB), fmt.Sprintf("%.1f%%", p.CPUPct)})
		}
		sections = append(sections, cardHeader("🧠", "Top by memory")+"\n"+preTable("lrr", rows))
	}
	if len(s.ContainerStats) > 0 {
		cs := make([]ContainerStat, 0, len(s.ContainerStats))
		for _, c := range s.ContainerStats {
			cs = append(cs, c)
		}
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].CPUPct != cs[j].CPUPct {
				return cs[i].CPUPct > cs[j].CPUPct
			}
			return cs[i].Name < cs[j].Name
		})
		rows := [][]string{}
		for _, c := range cs[:minInt(5, len(cs))] {
			rows = append(rows, []string{truncName(c.Name, maxNameRunes), fmt.Sprintf("%.1f%%", c.CPUPct), fmt.Sprintf("%.0fM", c.MemMiB)})
		}
		sections = append(sections, cardHeader("🐳", "Top containers")+"\n"+preTable("lrr", rows))
	}
	if len(sections) == 0 {
		return "no process data yet"
	}
	return strings.Join(sections, "\n\n")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (v viewCtx) history(days int) string {
	if v.Store == nil {
		return "🟢 no downtime recorded"
	}
	now := v.Snap.TS
	if now == 0 {
		now = time.Now().Unix()
	}
	evs, err := v.Store.Events(time.Unix(now, 0).AddDate(0, 0, -days).Unix(), now)
	if err != nil {
		return "error reading downtime: " + esc(err.Error())
	}
	return formatDowntimeList(evs, days)
}

func (v viewCtx) report() string {
	a := v.assess()
	parts := []string{v.header(a), v.systemCard(a), v.alerts()}
	if len(v.Snap.Disks) > 0 {
		parts = append(parts, v.disks())
	}
	if len(v.Snap.Containers) > 0 {
		parts = append(parts, v.docker())
	}
	if len(v.Snap.FailedUnits) > 0 {
		parts = append(parts, v.services())
	}
	if av := v.availabilityCard(); av != "" {
		parts = append(parts, av)
	}
	parts = append(parts, v.network(), v.muteLine())
	return strings.Join(parts, "\n\n")
}
