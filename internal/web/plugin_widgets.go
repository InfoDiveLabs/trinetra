package web

import (
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	widgetTones  = map[string]bool{"": true, "ok": true, "warn": true, "crit": true}
	widgetStates = map[string]bool{"up": true, "down": true, "unknown": true}
	widgetRanges = map[string]bool{"": true, "1h": true, "6h": true, "24h": true, "7d": true}
)

// validateRender enforces widget limits and that charts and actions reference only what the plugin may use.
func validateRender(res protocol.RenderResult, st plugin.Status) error {
	if len(res.Widgets) > protocol.MaxWidgetsPerSlot {
		return fmt.Errorf("too many widgets: %d", len(res.Widgets))
	}
	for i, w := range res.Widgets {
		if err := validateWidget(w, st); err != nil {
			return fmt.Errorf("widget %d: %w", i, err)
		}
	}
	return nil
}

func validateWidget(w protocol.Widget, st plugin.Status) error {
	set := map[protocol.WidgetKind]bool{
		protocol.WidgetTimeseries: w.Timeseries != nil, protocol.WidgetStat: w.Stat != nil,
		protocol.WidgetTable: w.Table != nil, protocol.WidgetKV: w.KV != nil, protocol.WidgetLog: w.Log != nil,
		protocol.WidgetForm: w.Form != nil, protocol.WidgetAction: w.Action != nil,
		protocol.WidgetText: w.Text != nil, protocol.WidgetStatus: w.Status != nil,
	}
	known, ok := set[w.Kind]
	if !ok {
		return fmt.Errorf("unknown kind %q", w.Kind)
	}
	n := 0
	for _, v := range set {
		if v {
			n++
		}
	}
	if !known || n != 1 {
		return fmt.Errorf("kind %q needs exactly its own payload", w.Kind)
	}
	if err := checkStrings(w.Title); err != nil {
		return err
	}
	switch w.Kind {
	case protocol.WidgetTimeseries:
		t := w.Timeseries
		if len(t.Series) == 0 || len(t.Series) > protocol.MaxSeriesPerChart {
			return fmt.Errorf("timeseries needs 1-%d series", protocol.MaxSeriesPerChart)
		}
		if !widgetRanges[t.Range] {
			return fmt.Errorf("bad range %q", t.Range)
		}
		if err := checkStrings(t.Unit); err != nil {
			return err
		}
		for _, s := range t.Series {
			if err := checkStrings(s.Metric, s.Label); err != nil {
				return err
			}
			if err := allowedMetric(s.Metric, st); err != nil {
				return err
			}
		}
	case protocol.WidgetStat:
		s := w.Stat
		if !widgetTones[s.Tone] {
			return fmt.Errorf("bad tone %q", s.Tone)
		}
		return checkStrings(s.Value, s.Unit, s.Hint)
	case protocol.WidgetTable:
		t := w.Table
		if len(t.Columns) > protocol.MaxTableColumns || len(t.Rows) > protocol.MaxTableRows {
			return fmt.Errorf("table too large")
		}
		if err := checkStrings(t.Columns...); err != nil {
			return err
		}
		for _, r := range t.Rows {
			if len(r) > protocol.MaxTableColumns {
				return fmt.Errorf("table row too wide")
			}
			if err := checkStrings(r...); err != nil {
				return err
			}
		}
	case protocol.WidgetKV:
		for _, kv := range w.KV.Items {
			if err := checkStrings(kv.Key, kv.Value); err != nil {
				return err
			}
		}
	case protocol.WidgetLog:
		if len(w.Log.Lines) > protocol.MaxLogLines {
			return fmt.Errorf("too many log lines")
		}
		return checkStrings(w.Log.Lines...)
	case protocol.WidgetForm:
		f := w.Form
		if _, ok := st.Manifest.ActionDecl(f.Action); !ok {
			return fmt.Errorf("form action %q is not declared", f.Action)
		}
		if err := checkStrings(f.Action, f.Submit); err != nil {
			return err
		}
		for _, fl := range f.Fields {
			if err := checkStrings(append([]string{fl.Name, fl.Label, fl.Type, fl.Value}, fl.Options...)...); err != nil {
				return err
			}
		}
	case protocol.WidgetAction:
		if _, ok := st.Manifest.ActionDecl(w.Action.Action); !ok {
			return fmt.Errorf("action %q is not declared", w.Action.Action)
		}
		for k, v := range w.Action.Params {
			if err := checkStrings(k, v); err != nil {
				return err
			}
		}
	case protocol.WidgetText:
		if err := checkStrings(w.Text.Text); err != nil {
			return err
		}
		if f := w.Text.Format; f != "" && f != "plain" && f != "lite" {
			return fmt.Errorf("bad text format %q", f)
		}
	case protocol.WidgetStatus:
		for _, it := range w.Status.Items {
			if !widgetStates[it.State] {
				return fmt.Errorf("bad status state %q", it.State)
			}
			if err := checkStrings(it.Name, it.Detail); err != nil {
				return err
			}
		}
	}
	return nil
}

func allowedMetric(metric string, st plugin.Status) error {
	if strings.HasPrefix(metric, "plugin.") {
		if strings.HasPrefix(metric, "plugin."+st.ID+".") {
			return nil
		}
		return fmt.Errorf("metric %q belongs to another plugin", metric)
	}
	for _, p := range st.Granted {
		if p == manifest.PermMetricsRead {
			return nil
		}
	}
	return fmt.Errorf("metric %q needs metrics.read", metric)
}

func checkStrings(ss ...string) error {
	for _, s := range ss {
		if len(s) > protocol.MaxWidgetString {
			return fmt.Errorf("string exceeds %d bytes", protocol.MaxWidgetString)
		}
	}
	return nil
}
