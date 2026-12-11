package web

import (
	"errors"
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
	refused, err := validateView(res, st)
	if err != nil {
		return err
	}
	for i := range res.Widgets {
		if why, ok := refused[i]; ok {
			return fmt.Errorf("widget %d: %s", i, why)
		}
	}
	return nil
}

type linkRefusal struct{ error }

// validateView is validateRender with refused link widgets returned by index instead of failing the view.
func validateView(res protocol.RenderResult, st plugin.Status) (map[int]string, error) {
	if len(res.Widgets) > protocol.MaxWidgetsPerSlot {
		return nil, fmt.Errorf("too many widgets: %d", len(res.Widgets))
	}
	var refused map[int]string
	for i, w := range res.Widgets {
		err := validateWidget(w, st)
		var lr linkRefusal
		switch {
		case err == nil:
		case errors.As(err, &lr):
			if refused == nil {
				refused = map[int]string{}
			}
			refused[i] = lr.Error()
		default:
			return nil, fmt.Errorf("widget %d: %w", i, err)
		}
	}
	return refused, nil
}

func validateWidget(w protocol.Widget, st plugin.Status) error {
	set := map[protocol.WidgetKind]bool{
		protocol.WidgetTimeseries: w.Timeseries != nil, protocol.WidgetStat: w.Stat != nil,
		protocol.WidgetTable: w.Table != nil, protocol.WidgetKV: w.KV != nil, protocol.WidgetLog: w.Log != nil,
		protocol.WidgetForm: w.Form != nil, protocol.WidgetAction: w.Action != nil,
		protocol.WidgetText: w.Text != nil, protocol.WidgetStatus: w.Status != nil, protocol.WidgetLink: w.Link != nil,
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
		return validateRowActions(t, st)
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
		decl, _ := st.Manifest.ActionDecl(f.Action)
		ticketed := decl.Permission != "" && manifest.InfoOf(decl.Permission).Ticketed()
		for _, fl := range f.Fields {
			if ticketed && fl.Name == "target" {
				return fmt.Errorf("form for ticketed action %q has a target field", f.Action)
			}
			if err := checkStrings(append([]string{fl.Name, fl.Label, fl.Type, fl.Value}, fl.Options...)...); err != nil {
				return err
			}
		}
	case protocol.WidgetAction:
		decl, ok := st.Manifest.ActionDecl(w.Action.Action)
		if !ok {
			return fmt.Errorf("action %q is not declared", w.Action.Action)
		}
		if t, has := w.Action.Params["target"]; has && decl.Permission != "" && manifest.InfoOf(decl.Permission).Ticketed() && !validRowTarget(t) {
			return fmt.Errorf("action %q: bad target", w.Action.Action)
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
	case protocol.WidgetLink:
		if err := validateLinks(w.Link); err != nil {
			return linkRefusal{err}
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

func validateLinks(l *protocol.LinkWidget) error {
	if err := checkStrings(l.Text); err != nil {
		return err
	}
	if strings.ContainsFunc(l.Text, unsafeRune) {
		return errors.New("link text has a bidi or C1 control character")
	}
	if len(l.Links) == 0 || len(l.Links) > protocol.MaxLinksPerWidget {
		return fmt.Errorf("link widget needs 1-%d links", protocol.MaxLinksPerWidget)
	}
	for i, k := range l.Links {
		if len(k.Label) == 0 || len(k.Label) > protocol.MaxLinkLabel {
			return fmt.Errorf("link %d: label needs 1-%d bytes", i, protocol.MaxLinkLabel)
		}
		for j := 0; j < len(k.Label); j++ {
			if c := k.Label[j]; c < 0x20 || c == 0x7f {
				return fmt.Errorf("link %d: label has a control character", i)
			}
		}
		if strings.ContainsFunc(k.Label, unsafeRune) {
			return fmt.Errorf("link %d: label has a bidi or C1 control character", i)
		}
		if _, err := linkURLHost(k.URL); err != nil {
			return fmt.Errorf("link %d: %w", i, err)
		}
	}
	return nil
}

func validateRowActions(t *protocol.TableWidget, st plugin.Status) error {
	if len(t.RowActions) == 0 && len(t.RowTargets) == 0 {
		return nil
	}
	if len(t.RowActions) != len(t.Rows) || len(t.RowTargets) != len(t.Rows) {
		return fmt.Errorf("row actions and targets must match the %d rows", len(t.Rows))
	}
	if len(t.Rows) > protocol.MaxActionRows {
		return fmt.Errorf("more than %d rows with actions", protocol.MaxActionRows)
	}
	for i, ids := range t.RowActions {
		if len(ids) > protocol.MaxRowActions {
			return fmt.Errorf("row %d: more than %d actions", i, protocol.MaxRowActions)
		}
		for _, id := range ids {
			if _, ok := st.Manifest.ActionDecl(id); !ok {
				return fmt.Errorf("row %d: action %q is not declared", i, id)
			}
		}
		if !validRowTarget(t.RowTargets[i]) {
			return fmt.Errorf("row %d: bad target", i)
		}
	}
	return nil
}

// validRowTarget reports whether s is 1 to 200 bytes of printable ASCII with no leading, trailing or doubled space.
func validRowTarget(s string) bool {
	if len(s) == 0 || len(s) > 200 || s[0] == ' ' || s[len(s)-1] == ' ' || strings.Contains(s, "  ") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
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
