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

func linkW(text string, links ...protocol.Link) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{Text: text, Links: links}}
}

func ghLink() protocol.Link {
	return protocol.Link{Label: "File on GitHub", URL: "https://github.com/InfoDiveLabs/trinetra/issues/new?title=x"}
}

func TestLinkWidgetRefusedURLs(t *testing.T) {
	st := testStatus()
	for _, u := range []string{
		"http://github.com/", "javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,x",
		"//github.com/x", "/x", "https://", "https://u:p@github.com/", "https://u@github.com/", "https://github.com/\nx",
		" https://github.com/", "https://github.com/\x7f", "https:github.com", "HTTPS://github.com/",
		"https://github.com\\@evil.example/", "https://github.com/" + strings.Repeat("a", protocol.MaxLinkURL-len("https://github.com/")+1),
	} {
		res := protocol.RenderResult{Widgets: []protocol.Widget{statW("1"), linkW("", protocol.Link{Label: "Go", URL: u})}}
		err := validateRender(res, st)
		if err == nil {
			t.Errorf("%q accepted", u)
			continue
		}
		if !strings.Contains(err.Error(), "widget 1") {
			t.Errorf("%q: error lacks widget index: %v", u, err)
		}
	}
}

func TestLinkWidgetAccepts8192ByteURL(t *testing.T) {
	u := "https://github.com/" + strings.Repeat("a", protocol.MaxLinkURL-len("https://github.com/"))
	if len(u) != 8192 {
		t.Fatalf("len %d", len(u))
	}
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{linkW("", protocol.Link{Label: "Go", URL: u})}}, testStatus()); err != nil {
		t.Fatalf("8192-byte url refused: %v", err)
	}
}

func TestLinkWidgetLinkCount(t *testing.T) {
	st := testStatus()
	for n, ok := range map[int]bool{0: false, 1: true, 4: true, 5: false} {
		links := make([]protocol.Link, n)
		for i := range links {
			links[i] = ghLink()
		}
		err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{linkW("t", links...)}}, st)
		if (err == nil) != ok {
			t.Errorf("%d links: err=%v", n, err)
		}
	}
}

func TestLinkWidgetLabelBounds(t *testing.T) {
	st := testStatus()
	for label, ok := range map[string]bool{
		"":  false,
		"x": true,
		strings.Repeat("x", protocol.MaxLinkLabel):   true,
		strings.Repeat("x", protocol.MaxLinkLabel+1): false,
		"a\nb":  false,
		"a\tb":  false,
		"a\x00": false,
		"a\x7f": false,
	} {
		err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{linkW("", protocol.Link{Label: label, URL: "https://github.com/"})}}, st)
		if (err == nil) != ok {
			t.Errorf("label %q: err=%v", label, err)
		}
	}
	long := linkW(strings.Repeat("x", protocol.MaxWidgetString+1), ghLink())
	if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{long}}, st); err == nil {
		t.Error("oversized text accepted")
	}
}

func TestLinkWidgetNeedsOnlyItsPayload(t *testing.T) {
	st := testStatus()
	for _, w := range []protocol.Widget{
		{Kind: protocol.WidgetLink, Text: &protocol.TextWidget{Text: "x"}},
		{Kind: protocol.WidgetLink},
		func() protocol.Widget { w := linkW("", ghLink()); w.Text = &protocol.TextWidget{Text: "x"}; return w }(),
		{Kind: protocol.WidgetText, Link: &protocol.LinkWidget{Links: []protocol.Link{ghLink()}}},
	} {
		if err := validateRender(protocol.RenderResult{Widgets: []protocol.Widget{w}}, st); err == nil {
			t.Errorf("%+v accepted", w)
		}
	}
}
