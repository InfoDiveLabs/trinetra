package pluginsdk

import (
	"net/url"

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

// TypedTable is a table of typed cells; each row of cells holds one cell per column.
func TypedTable(title string, cols []protocol.Column, cells [][]protocol.Cell) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetTable, Title: title, Table: &protocol.TableWidget{Cols: cols, Cells: cells}}
}

// Col is a typed-table column with default alignment and width.
func Col(label string) protocol.Column { return protocol.Column{Label: label} }

// TextCell is a plain text cell.
func TextCell(s string) protocol.Cell { return protocol.Cell{Text: s} }

// BadgeCell is a badge in tone "", ok, warn, crit or muted.
func BadgeCell(s, tone string) protocol.Cell { return protocol.Cell{Text: s, Tone: tone, Badge: true} }

// MeterCell is a bar filled to v (0..1) with label as its text; row cells refuse it.
func MeterCell(label string, v float64, tone string) protocol.Cell {
	return protocol.Cell{Text: label, Tone: tone, Meter: &v}
}

// EmptyCell renders as the host's em-dash.
func EmptyCell() protocol.Cell { return protocol.Cell{Empty: true} }

// LinkCell is text linking to href, an https URL or a Ref* reference.
func LinkCell(s, href string) protocol.Cell { return protocol.Cell{Text: s, Href: href} }

// Code is monospace text the host shows with a copy button.
func Code(title, text string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetText, Title: title, Text: &protocol.TextWidget{Text: text, Format: "code"}}
}

// Compact returns w drawn as a tight card with a one-line title.
func Compact(w protocol.Widget) protocol.Widget {
	w.Variant = "compact"
	return w
}

// Bare returns w drawn without a card.
func Bare(w protocol.Widget) protocol.Widget {
	w.Variant = "bare"
	return w
}

// Grouped returns copies of ws that share one card; group is 1 to 32 bytes of [a-z0-9-].
func Grouped(group string, ws ...protocol.Widget) []protocol.Widget {
	out := make([]protocol.Widget, len(ws))
	for i, w := range ws {
		w.Group = group
		out[i] = w
	}
	return out
}

// RefSettings links to the plugin's own Integrations page.
func RefSettings() string { return "trinetra:settings" }

// RefPage links to the plugin's declared nav.page slotID.
func RefPage(slotID string) string { return "trinetra:page/" + slotID }

// RefPageParam links to the plugin's declared nav.page slotID with one parameter, which reaches that page as SlotContext.Params[key].
func RefPageParam(slotID, key, val string) string {
	return RefPage(slotID) + "?" + url.Values{key: {val}}.Encode()
}

// RefCore links to the core page name, with kv as key, value pairs such as RefCore("alert", "key", k).
func RefCore(name string, kv ...string) string {
	ref := "trinetra:core/" + name
	if len(kv) == 0 {
		return ref
	}
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		val := ""
		if i+1 < len(kv) {
			val = kv[i+1]
		}
		v.Add(kv[i], val)
	}
	return ref + "?" + v.Encode()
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
