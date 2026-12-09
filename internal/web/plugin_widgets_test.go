package web

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func testStatus(perms ...manifest.Permission) plugin.Status {
	var st plugin.Status
	st.ID = "demo"
	st.Granted = perms
	st.Manifest = manifest.Manifest{
		ID: "demo", Name: "Demo",
		Contributes: manifest.Contributes{Actions: []manifest.ActionDecl{{ID: "restart", Label: "Restart", MinRole: manifest.RoleAdmin, Mutating: true}}},
	}
	return st
}

func statW(v string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: v}}
}

func TestValidateRenderLimits(t *testing.T) {
	st := testStatus()
	var many []protocol.Widget
	for i := 0; i <= protocol.MaxWidgetsPerSlot; i++ {
		many = append(many, statW("1"))
	}
	if err := validateRender(protocol.RenderResult{Widgets: many}, st); err == nil {
		t.Error("too many widgets accepted")
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{statW(strings.Repeat("x", protocol.MaxWidgetString+1))}}, st); err == nil {
		t.Error("oversize string accepted")
	}
	rows := make([][]string, protocol.MaxTableRows+1)
	tw := protocol.Widget{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"a"}, Rows: rows}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tw}}, st); err == nil {
		t.Error("too many rows accepted")
	}
	cols := make([]string, protocol.MaxTableColumns+1)
	tw = protocol.Widget{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: cols}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tw}}, st); err == nil {
		t.Error("too many columns accepted")
	}
	lw := protocol.Widget{Kind: protocol.WidgetLog, Log: &protocol.LogWidget{Lines: make([]string, protocol.MaxLogLines+1)}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{lw}}, st); err == nil {
		t.Error("too many log lines accepted")
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{statW("ok")}}, st); err != nil {
		t.Errorf("valid render rejected: %v", err)
	}
	badTone := protocol.Widget{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Tone: "purple"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{badTone}}, st); err == nil {
		t.Error("bad tone accepted")
	}
	badState := protocol.Widget{Kind: protocol.WidgetStatus, Status: &protocol.StatusWidget{Items: []protocol.StatusItem{{Name: "a", State: "maybe"}}}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{badState}}, st); err == nil {
		t.Error("bad status state accepted")
	}
	badRange := protocol.Widget{Kind: protocol.WidgetTimeseries, Timeseries: &protocol.TimeseriesWidget{Series: []protocol.SeriesRef{{Metric: "plugin.demo.x"}}, Range: "3d"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{badRange}}, st); err == nil {
		t.Error("bad range accepted")
	}
}

func tsW(metric string) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetTimeseries, Timeseries: &protocol.TimeseriesWidget{Series: []protocol.SeriesRef{{Metric: metric}}}}
}

func TestValidateRenderRejectsForeignMetric(t *testing.T) {
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tsW("plugin.other.x")}}, testStatus()); err == nil {
		t.Error("foreign plugin metric accepted")
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tsW("cpu")}}, testStatus()); err == nil {
		t.Error("core metric accepted without metrics.read")
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tsW("plugin.demo.x")}}, testStatus()); err != nil {
		t.Errorf("own metric rejected: %v", err)
	}
}

func TestValidateRenderAllowsCoreMetricWithMetricsRead(t *testing.T) {
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tsW("cpu")}}, testStatus(manifest.PermMetricsRead)); err != nil {
		t.Errorf("core metric rejected with metrics.read: %v", err)
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{tsW("plugin.other.x")}}, testStatus(manifest.PermMetricsRead)); err == nil {
		t.Error("foreign plugin metric accepted even with metrics.read")
	}
}

func TestValidateRenderRejectsUndeclaredAction(t *testing.T) {
	st := testStatus()
	a := protocol.Widget{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "nuke"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{a}}, st); err == nil {
		t.Error("undeclared action accepted")
	}
	f := protocol.Widget{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "nuke"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{f}}, st); err == nil {
		t.Error("undeclared form action accepted")
	}
	ok := protocol.Widget{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{ok}}, st); err != nil {
		t.Errorf("declared action rejected: %v", err)
	}
}

func TestValidateRenderExactlyOnePayload(t *testing.T) {
	st := testStatus()
	none := protocol.Widget{Kind: protocol.WidgetStat}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{none}}, st); err == nil {
		t.Error("missing payload accepted")
	}
	two := statW("1")
	two.Text = &protocol.TextWidget{Text: "x"}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{two}}, st); err == nil {
		t.Error("two payloads accepted")
	}
	unk := protocol.Widget{Kind: "iframe", Stat: &protocol.StatWidget{Value: "1"}}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{unk}}, st); err == nil {
		t.Error("unknown kind accepted")
	}
}
