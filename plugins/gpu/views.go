package main

import (
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const emptyHint = "No GPU found. NVIDIA cards need nvidia-smi from the driver; AMD and Intel cards are read from /sys/class/drm."

// View is what the slots render: the latest GPUs and notes about problems and limits.
type View struct {
	GPUs  []GPU
	Total int
	Notes []string
}

func pct(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", *p)
}

func memText(g GPU) string {
	p, ok := g.MemPct()
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.0f%% (%.0f of %.0f MB)", p, *g.MemUsedMB, *g.MemTotalMB)
}

func unit(p *float64, f, u string) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf(f, *p) + u
}

func notesWidget(v View) []pluginsdk.Widget {
	if len(v.Notes) == 0 {
		return nil
	}
	return []pluginsdk.Widget{pluginsdk.Text("Notes", strings.Join(v.Notes, "\n"))}
}

func chart(title, unitName, metric string, gpus []GPU, has func(GPU) bool) pluginsdk.Widget {
	var refs []pluginsdk.SeriesRef
	for _, g := range gpus {
		if len(refs) == pluginsdk.MaxSeriesPerChart {
			break
		}
		if has(g) {
			refs = append(refs, pluginsdk.Series("gpu."+g.ID+"."+metric, g.ID))
		}
	}
	return pluginsdk.Timeseries(title, unitName, refs...)
}

// Section renders the host overview section: a GPU table and utilisation and temperature graphs.
func Section(v View) []pluginsdk.Widget {
	if len(v.GPUs) == 0 {
		return append(notesWidget(v), pluginsdk.Text("GPU", emptyHint))
	}
	rows := make([][]string, 0, len(v.GPUs))
	for _, g := range v.GPUs {
		rows = append(rows, []string{g.ID, g.Name, pct(g.Util), memText(g), unit(g.TempC, "%.0f", " C"), unit(g.PowerW, "%.0f", " W"), unit(g.FreqMHz, "%.0f", " MHz")})
	}
	out := notesWidget(v)
	out = append(out, pluginsdk.Table("GPUs", []string{"GPU", "Name", "Utilisation", "Memory", "Temperature", "Power", "Frequency"}, rows))
	out = append(out,
		chart("Utilisation", "%", "util_pct", v.GPUs, func(g GPU) bool { return g.Util != nil }),
		chart("Temperature", "C", "temp_c", v.GPUs, func(g GPU) bool { return g.TempC != nil }))
	return out
}

// Panel renders the dashboard panel: busiest GPU, hottest GPU and a utilisation graph.
func Panel(v View, warn float64) []pluginsdk.Widget {
	if len(v.GPUs) == 0 {
		return append(notesWidget(v), pluginsdk.Text("GPU", emptyHint))
	}
	var busy, hot *GPU
	for i := range v.GPUs {
		g := &v.GPUs[i]
		if g.Util != nil && (busy == nil || *g.Util > *busy.Util) {
			busy = g
		}
		if g.TempC != nil && (hot == nil || *g.TempC > *hot.TempC) {
			hot = g
		}
	}
	out := notesWidget(v)
	out = append(out, pluginsdk.Stat("GPUs", fmt.Sprint(len(v.GPUs)), ""))
	if busy != nil {
		out = append(out, pluginsdk.Stat("Busiest GPU "+busy.ID, fmt.Sprintf("%.0f", *busy.Util), "%"))
	}
	if hot != nil {
		w := pluginsdk.Stat("Hottest GPU "+hot.ID, fmt.Sprintf("%.0f", *hot.TempC), "C")
		tone := "ok"
		if *hot.TempC >= warn {
			tone = "warn"
		}
		out = append(out, pluginsdk.StatTone(w, tone))
	}
	return append(out, chart("Utilisation", "%", "util_pct", v.GPUs, func(g GPU) bool { return g.Util != nil }))
}
