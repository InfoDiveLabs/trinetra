package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func slotReq(slotID string) plugin.UIRequest {
	return plugin.UIRequest{PluginID: "demo", Request: protocol.SlotRequest{Slot: manifest.SlotNavPage, SlotID: slotID}}
}

func renderWith(t *testing.T, m *fakeManager, req plugin.UIRequest) string {
	t.Helper()
	d := Deps{Plugins: func() plugin.Manager { return m }}
	r := httptest.NewRequest(http.MethodGet, "/p/demo/main", nil)
	h, _, _ := renderSlot(context.Background(), d, r, req)
	return string(h)
}

func TestRenderSlotErrorCardOnError(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, errors.New("boom")
	}
	out := renderWith(t, m, slotReq("main"))
	for _, want := range []string{"plugin-error", "Demo Plugin", "failed", "Details are in the plugin's log"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestRenderSlotErrorCardOnTimeout(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.delay["demo/main"] = 3 * time.Second
	start := time.Now()
	out := renderWith(t, m, slotReq("main"))
	if el := time.Since(start); el >= 3*time.Second {
		t.Fatalf("render blocked for %v", el)
	}
	if !strings.Contains(out, "timed out") {
		t.Errorf("want timed out card: %s", out)
	}
}

func TestRenderSlotErrorCardOnDeadlineError(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, protocol.ErrDeadline
	}
	if out := renderWith(t, m, slotReq("main")); !strings.Contains(out, "timed out") {
		t.Errorf("want timed out: %s", out)
	}
}

func TestRenderSlotNotRunning(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, protocol.ErrNotRunning
	}
	if out := renderWith(t, m, slotReq("main")); !strings.Contains(out, "is not running") {
		t.Errorf("want not running: %s", out)
	}
	if out := renderWith(t, newFakeManager(), slotReq("main")); !strings.Contains(out, "is not running") {
		t.Errorf("uninstalled plugin: %s", out)
	}
}

func TestRenderSlotErrorCardOnInvalidSpec(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetStat}}}, nil
	}
	if out := renderWith(t, m, slotReq("main")); !strings.Contains(out, "returned an invalid view") {
		t.Errorf("want invalid view: %s", out)
	}
}

func TestRenderSlotNeverEchoesPluginErrorText(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, errors.New("<b>SECRET-MSG</b>")
	}
	if out := renderWith(t, m, slotReq("main")); strings.Contains(out, "SECRET-MSG") {
		t.Errorf("plugin error text leaked: %s", out)
	}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1", Tone: "SECRET-TONE"}}}}, nil
	}
	if out := renderWith(t, m, slotReq("main")); strings.Contains(out, "SECRET-TONE") {
		t.Errorf("validation text leaked: %s", out)
	}
}

func TestRenderEachWidgetKind(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetTimeseries, Title: "TS", Timeseries: &protocol.TimeseriesWidget{Series: []protocol.SeriesRef{{Metric: "plugin.demo.a", Label: "A"}, {Metric: "plugin.demo.b"}}, Range: "24h", Unit: "ms"}},
			{Kind: protocol.WidgetStat, Title: "ST", Stat: &protocol.StatWidget{Value: "42", Unit: "ms", Hint: "hinty", Tone: "warn"}},
			{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"Col1"}, Rows: [][]string{{"<i>cell</i>"}}}},
			{Kind: protocol.WidgetKV, KV: &protocol.KVWidget{Items: []protocol.KV{{Key: "k1", Value: "v1"}}}},
			{Kind: protocol.WidgetLog, Log: &protocol.LogWidget{Lines: []string{"line-one", "line-two"}}},
			{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "ping", Submit: "Go", Fields: []protocol.FormField{
				{Name: "host", Label: "Host", Type: "string", Value: "h1"},
				{Name: "mode", Label: "Mode", Type: "enum", Options: []string{"a", "b"}},
				{Name: "on", Label: "On", Type: "boolean", Value: "true"},
				{Name: "pw", Label: "Pw", Type: "secret", Value: "leaky"},
			}}},
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "restart", Params: map[string]string{"svc": "x"}}},
			{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "**bold** <u>x</u>", Format: "lite"}},
			{Kind: protocol.WidgetStatus, Status: &protocol.StatusWidget{Items: []protocol.StatusItem{{Name: "svc", State: "down", Detail: "d"}}}},
		}}, nil
	}
	r := httptest.NewRequest(http.MethodGet, "/p/demo/main", nil)
	r = r.WithContext(context.WithValue(r.Context(), userCtxKey{}, &User{ID: "u", Name: "u", Role: RoleAdmin}))
	h, _, _ := renderSlot(context.Background(), Deps{Plugins: func() plugin.Manager { return m }}, r, slotReq("main"))
	out := string(h)
	for _, want := range []string{
		`data-metrics="plugin.demo.a,plugin.demo.b"`, `data-labels="A,plugin.demo.b"`, `data-range="24h"`,
		"42", "hinty", "Col1", "&lt;i&gt;cell&lt;/i&gt;", "k1", "line-two",
		`action="/plugins/confirm"`, `name="csrf_token"`, `name="param.host"`, `<select`, `type="checkbox"`, `type="password"`,
		"Restart it", `data-plugin-confirm`, `href="/plugins/confirm?action=restart&amp;param.svc=x&amp;plugin=demo"`,
		"<strong>bold</strong>", "&lt;u&gt;x&lt;/u&gt;", "led crit",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "leaky") || strings.Contains(out, "data-confirm=") || strings.Contains(out, `name="confirmed"`) {
		t.Error("secret field value echoed")
	}
	if strings.Contains(out, "<script") || strings.Contains(out, "onclick") {
		t.Error("inline script in output")
	}
}

func TestTimeseriesUsesSeriesAPI(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetTimeseries, Timeseries: &protocol.TimeseriesWidget{Series: []protocol.SeriesRef{{Metric: "plugin.demo.a"}}}}}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	if !strings.Contains(out, "data-plugin-chart") || !strings.Contains(out, `data-range="6h"`) {
		t.Errorf("chart container missing or range not defaulted: %s", out)
	}
	if strings.Contains(out, "<canvas") || strings.Contains(out, "<svg") {
		t.Errorf("points must come through /api/series, not inline: %s", out)
	}
}

func TestRenderSlotPassesUserAndNode(t *testing.T) {
	m := newFakeManager(demoStatus())
	d := Deps{Plugins: func() plugin.Manager { return m }}
	r := httptest.NewRequest(http.MethodGet, "/p/demo/main", nil)
	req := slotReq("main")
	req.Node = "n1"
	renderSlot(context.Background(), d, r, req)
	if len(m.renders) != 1 || m.renders[0].Node != "n1" {
		t.Errorf("node not passed: %+v", m.renders)
	}
}

func TestLinkWidgetRendersSafely(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{
			Text:  `<img src=x onerror=alert(1)> panic in sampler`,
			Links: []protocol.Link{{Label: `<script>x</script>`, URL: `https://github.com/o/r/issues/new?title="a"&body=b<c>`}},
		}}}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	for _, bad := range []string{"<script>", "<img", `"a"`, "&body", "<c>", "javascript:", "ZgotmplZ"} {
		if strings.Contains(out, bad) {
			t.Errorf("unescaped %q in:\n%s", bad, out)
		}
	}
	for _, want := range []string{
		"&lt;script&gt;x&lt;/script&gt;", "&lt;img src=x onerror=alert(1)&gt; panic in sampler",
		`href="https://github.com/o/r/issues/new?title=%22a%22&amp;body=b%3cc%3e"`,
		`target="_blank" rel="noopener noreferrer nofollow"`, ">github.com<",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n, m := strings.Count(out, `target="_blank"`), strings.Count(out, `rel="noopener noreferrer nofollow"`); n != 1 || m != 1 {
		t.Errorf("target=%d rel=%d", n, m)
	}
}

func TestLinkWidgetRendersEveryLinkWithItsHost(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{
			Links: []protocol.Link{{Label: "One", URL: "https://github.com/a"}, {Label: "Two", URL: "https://docs.example.org:8443/b"}},
		}}}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	for _, want := range []string{">One<", ">Two<", ">github.com<", ">docs.example.org:8443<"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, `rel="noopener noreferrer nofollow"`) != 2 || strings.Contains(out, "pw-link-text") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestLinkWidgetShowsLookalikeHostAsPunycode(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{
			Links: []protocol.Link{{Label: "File on GitHub", URL: "https://g\u0456thub.com/o/r/issues/new"}},
		}}}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	if !strings.Contains(out, `<span class="note pw-link-host">xn--gthub-n2e.com</span>`) {
		t.Errorf("punycode host not shown:\n%s", out)
	}
	if strings.Contains(out, ">g\u0456thub.com<") || strings.Contains(out, ">github.com<") {
		t.Errorf("lookalike host shown as unicode:\n%s", out)
	}
}

func TestRefusedLinkWidgetLeavesOthersRendered(t *testing.T) {
	sink := &reportSink{}
	_, fwd := withForwardDefault(t, sink.report)
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetStat, Title: "First", Stat: &protocol.StatWidget{Value: "11"}},
			{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{Links: []protocol.Link{{Label: "Bad", URL: "https://1.2.3.4/x"}}}},
			{Kind: protocol.WidgetStat, Title: "Third", Stat: &protocol.StatWidget{Value: "33"}},
		}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	for _, want := range []string{"First", ">11<", "Third", ">33<", "plugin-error", "this link was refused: link 0: url host is an ip address"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "invalid view") || strings.Contains(out, "1.2.3.4") || strings.Contains(out, ">Bad<") {
		t.Errorf("refused link leaked or whole view refused:\n%s", out)
	}
	fwd.Close()
	recs, _ := sink.snapshot()
	found := false
	for _, r := range recs {
		found = found || r.Level == errlog.LevelWarn && strings.Contains(r.Msg, "widget 1") && strings.Contains(r.Msg, "url host is an ip address")
	}
	if !found {
		t.Errorf("reason not journaled: %+v", recs)
	}
}

func TestStructuralErrorStillRefusesWholeView(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{Links: []protocol.Link{{Label: "Bad", URL: "http://x.example/"}}}},
			{Kind: protocol.WidgetLink},
		}}, nil
	}
	if out := renderWith(t, m, slotReq("main")); !strings.Contains(out, "returned an invalid view") {
		t.Errorf("want invalid view: %s", out)
	}
}
