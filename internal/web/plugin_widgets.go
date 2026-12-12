package web

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	widgetTones  = map[string]bool{"": true, "ok": true, "warn": true, "crit": true}
	widgetStates = map[string]bool{"up": true, "down": true, "unknown": true}
	widgetRanges = map[string]bool{"": true, "1h": true, "6h": true, "24h": true, "7d": true}
	widgetGroup  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	colAligns    = map[string]bool{"": true, "start": true, "end": true, "center": true}
	colWidths    = map[string]bool{"": true, "auto": true, "narrow": true, "wide": true, "fill": true}
	colPriority  = map[string]bool{"": true, "title": true, "low": true}
)

// validateRender enforces widget limits and that charts and actions reference only what the plugin may use.
func validateRender(res protocol.RenderResult, st plugin.Status) error {
	refused, err := validateView(res, st)
	if err != nil {
		return err
	}
	for i := range res.Widgets {
		if why, ok := refused[i]; ok {
			return fmt.Errorf("widget %d: %s", i, why.Why)
		}
	}
	return nil
}

type linkRefusal struct{ error }

type textRefusal struct{ error }

// refusal is why one widget is shown as a refusal card instead of rendered.
type refusal struct{ Lead, Why string }

func (r refusal) String() string { return r.Lead + ": " + r.Why }

// validateView is validateRender with refused widgets (bad links, bidi or C1 text) returned by index instead of failing the view.
func validateView(res protocol.RenderResult, st plugin.Status) (map[int]refusal, error) {
	if res.State != "" && res.State != "unconfigured" {
		return nil, fmt.Errorf("bad state %q", res.State)
	}
	if len(res.Widgets) > protocol.MaxWidgetsPerSlot {
		return nil, fmt.Errorf("too many widgets: %d", len(res.Widgets))
	}
	var refused map[int]refusal
	for i, w := range res.Widgets {
		err := validateWidget(w, st)
		var lr linkRefusal
		var tr textRefusal
		switch {
		case err == nil:
		case errors.As(err, &tr), errors.As(err, &lr):
			if refused == nil {
				refused = map[int]refusal{}
			}
			if tr.error != nil {
				refused[i] = refusal{"this widget was refused", tr.Error()}
			} else {
				refused[i] = refusal{"this link was refused", lr.Error()}
			}
		default:
			return nil, fmt.Errorf("widget %d: %w", i, err)
		}
	}
	return refused, nil
}

func validateWidget(w protocol.Widget, st plugin.Status) error {
	if err := checkWidget(w, st); err != nil {
		return err
	}
	return refuseWidget(w, st)
}

func checkWidget(w protocol.Widget, st plugin.Status) error {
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
	if w.Variant != "" && w.Variant != "compact" && w.Variant != "bare" {
		return fmt.Errorf("bad variant %q", w.Variant)
	}
	if w.Group != "" && !widgetGroup.MatchString(w.Group) {
		return fmt.Errorf("bad group %.40q", w.Group)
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
		return checkStrings(s.Value, s.Unit, s.Hint, s.Href)
	case protocol.WidgetTable:
		return validateTable(w.Table, st)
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
		if t, has := w.Action.Params["target"]; has && decl.Permission != "" && manifest.InfoOf(decl.Permission).Ticketed() && !protocol.ValidRowKey(t) {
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
		if f := w.Text.Format; f != "" && f != "plain" && f != "lite" && f != "code" {
			return fmt.Errorf("bad text format %q", f)
		}
	case protocol.WidgetLink:
		if err := validateLinks(w.Link, st); err != nil {
			var tr textRefusal
			if errors.As(err, &tr) {
				return err
			}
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

// refuseWidget refuses a structurally valid widget whose title, column label or cell holds bidi or C1 controls, or whose stat or cell link does not resolve.
func refuseWidget(w protocol.Widget, st plugin.Status) error {
	if plugin.HasBidiOrC1(w.Title) {
		return textRefusal{errors.New("its title has a bidi or C1 control character")}
	}
	switch {
	case w.Kind == protocol.WidgetStat && w.Stat.Href != "":
		if _, err := resolveRef(w.Stat.Href, st, ""); err != nil {
			return linkRefusal{fmt.Errorf("stat link: %w", err)}
		}
	case w.Kind == protocol.WidgetKV:
		for i, kv := range w.KV.Items {
			if plugin.HasBidiOrC1(kv.Key) {
				return textRefusal{fmt.Errorf("item %d: key has a bidi or C1 control character", i+1)}
			}
		}
	case w.Kind == protocol.WidgetStatus:
		for i, it := range w.Status.Items {
			if plugin.HasBidiOrC1(it.Name) {
				return textRefusal{fmt.Errorf("item %d: name has a bidi or C1 control character", i+1)}
			}
		}
	case w.Kind == protocol.WidgetForm:
		if plugin.HasBidiOrC1(w.Form.Submit) {
			return textRefusal{errors.New("submit label has a bidi or C1 control character")}
		}
		for i, f := range w.Form.Fields {
			if plugin.HasBidiOrC1(f.Label) {
				return textRefusal{fmt.Errorf("field %d: label has a bidi or C1 control character", i+1)}
			}
		}
	case w.Kind == protocol.WidgetTable:
		for i, c := range w.Table.Columns {
			if plugin.HasBidiOrC1(c) {
				return textRefusal{fmt.Errorf("column %d: label has a bidi or C1 control character", i)}
			}
		}
		for i, c := range w.Table.Cols {
			if plugin.HasBidiOrC1(c.Label) {
				return textRefusal{fmt.Errorf("column %d: label has a bidi or C1 control character", i)}
			}
		}
		for i, row := range w.Table.Cells {
			for j, c := range row {
				if plugin.HasBidiOrC1(c.Text) {
					return textRefusal{fmt.Errorf("cell %d,%d: text has a bidi or C1 control character", i, j)}
				}
				if c.Href == "" {
					continue
				}
				if _, err := resolveRef(c.Href, st, ""); err != nil {
					return linkRefusal{fmt.Errorf("cell %d,%d: %w", i, j, err)}
				}
			}
		}
	}
	return nil
}

func validateTable(t *protocol.TableWidget, st plugin.Status) error {
	if t.Layout != "" && t.Layout != "scroll" {
		return fmt.Errorf("bad table layout %q", t.Layout)
	}
	legacy, typed := len(t.Columns) > 0 || len(t.Rows) > 0, len(t.Cols) > 0 || len(t.Cells) > 0
	if legacy && typed {
		return errors.New("table sets both columns and rows, and cols and cells")
	}
	if typed {
		if err := validateTypedTable(t); err != nil {
			return err
		}
		return validateRowActions(t, len(t.Cells), st)
	}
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
	return validateRowActions(t, len(t.Rows), st)
}

func validateTypedTable(t *protocol.TableWidget) error {
	if len(t.Cols) == 0 {
		return errors.New("typed table needs cols")
	}
	if len(t.Cols) > protocol.MaxTableColumns || len(t.Cells) > protocol.MaxTableRows {
		return fmt.Errorf("table too large")
	}
	titles := 0
	for i, c := range t.Cols {
		if !colAligns[c.Align] || !colWidths[c.Width] || !colPriority[c.Priority] {
			return fmt.Errorf("column %d: bad align, width or priority", i)
		}
		if c.Priority == "title" {
			titles++
		}
		if err := checkStrings(c.Label); err != nil {
			return err
		}
	}
	if titles > 1 {
		return errors.New("more than one title column")
	}
	for i, row := range t.Cells {
		if len(row) != len(t.Cols) {
			return fmt.Errorf("row %d has %d cells for %d cols", i, len(row), len(t.Cols))
		}
		for _, c := range row {
			if err := clampMeter(c).Valid(false); err != nil {
				return fmt.Errorf("row %d: %w", i, err)
			}
			if err := checkStrings(c.Text, c.Href); err != nil {
				return err
			}
		}
	}
	return nil
}

// clampMeter pins a table cell's meter into 0..1 and drops a NaN one, so one bad cell never refuses the view.
func clampMeter(c protocol.Cell) protocol.Cell {
	if c.Meter == nil {
		return c
	}
	m := *c.Meter
	switch {
	case math.IsNaN(m):
		c.Meter = nil
	case m < 0 || m > 1:
		m = min(max(m, 0), 1)
		c.Meter = &m
	}
	return c
}

func validateLinks(l *protocol.LinkWidget, st plugin.Status) error {
	if err := checkStrings(l.Text); err != nil {
		return err
	}
	if plugin.HasBidiOrC1(l.Text) {
		return textRefusal{errors.New("link text has a bidi or C1 control character")}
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
		if plugin.HasBidiOrC1(k.Label) {
			return textRefusal{fmt.Errorf("link %d: label has a bidi or C1 control character", i)}
		}
		if _, err := resolveRef(k.URL, st, ""); err != nil {
			return fmt.Errorf("link %d: %w", i, err)
		}
	}
	return nil
}

func validateRowActions(t *protocol.TableWidget, rows int, st plugin.Status) error {
	if len(t.RowActions) == 0 && len(t.RowTargets) == 0 {
		return nil
	}
	if len(t.RowActions) != rows || len(t.RowTargets) != rows {
		return fmt.Errorf("row actions and targets must match the %d rows", rows)
	}
	if rows > protocol.MaxActionRows {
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
		if !protocol.ValidRowKey(t.RowTargets[i]) {
			return fmt.Errorf("row %d: bad target", i)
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
