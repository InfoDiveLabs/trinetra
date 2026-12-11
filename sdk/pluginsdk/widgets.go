package pluginsdk

import (
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const localMarker = "pluginLocal:"

// Stat is a single-value tile.
func Stat(title, value, unit string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetStat, Title: title, Stat: &protocol.StatWidget{Value: value, Unit: unit}}
}

// StatTone returns w, a stat widget, with its tone set to ok, warn or crit.
func StatTone(w protocol.Widget, tone string) protocol.Widget {
	if w.Stat != nil {
		s := *w.Stat
		s.Tone = tone
		w.Stat = &s
	}
	return w
}

// Timeseries is a chart of one or more series.
func Timeseries(title, unit string, series ...protocol.SeriesRef) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetTimeseries, Title: title, Timeseries: &protocol.TimeseriesWidget{Series: series, Unit: unit}}
}

// Series references one of the plugin's own metrics by its plugin-local name; the SDK adds the plugin.<id>. prefix when a slot is rendered.
func Series(metric, label string) protocol.SeriesRef {
	return protocol.SeriesRef{Metric: localMarker + metric, Label: label}
}

// Table is a grid of strings.
func Table(title string, columns []string, rows [][]string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetTable, Title: title, Table: &protocol.TableWidget{Columns: columns, Rows: rows}}
}

// KV is a key/value list.
func KV(title string, kv ...protocol.KV) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetKV, Title: title, KV: &protocol.KVWidget{Items: kv}}
}

// Log is a block of log lines.
func Log(title string, lines []string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetLog, Title: title, Log: &protocol.LogWidget{Lines: lines}}
}

// Text is a plain-text paragraph.
func Text(title, text string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetText, Title: title, Text: &protocol.TextWidget{Text: text, Format: "plain"}}
}

// Status is a list of named up/down items.
func Status(title string, items ...protocol.StatusItem) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetStatus, Title: title, Status: &protocol.StatusWidget{Items: items}}
}

// Action is a button that invokes a declared action.
func Action(actionID string, params map[string]string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: actionID, Params: params}}
}

// Form is an input form submitted to a declared action.
func Form(title, actionID, submit string, fields ...protocol.FormField) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetForm, Title: title, Form: &protocol.FormWidget{Action: actionID, Fields: fields, Submit: submit}}
}

// Link is optional text and 1 to MaxLinksPerWidget https links that open in a new tab.
func Link(title, text string, links ...protocol.Link) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetLink, Title: title, Link: &protocol.LinkWidget{Text: text, Links: links}}
}

func resolveLocal(ws []protocol.Widget, pluginID string) []protocol.Widget {
	for i := range ws {
		t := ws[i].Timeseries
		if t == nil {
			continue
		}
		refs := make([]protocol.SeriesRef, len(t.Series))
		for j, r := range t.Series {
			if len(r.Metric) > len(localMarker) && r.Metric[:len(localMarker)] == localMarker {
				r.Metric = "plugin." + pluginID + "." + r.Metric[len(localMarker):]
			}
			refs[j] = r
		}
		nt := *t
		nt.Series = refs
		ws[i].Timeseries = &nt
	}
	return ws
}
