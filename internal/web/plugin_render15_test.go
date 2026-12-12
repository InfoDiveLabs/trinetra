package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func render15(t *testing.T, c widgetCtx, ws ...protocol.Widget) string {
	t.Helper()
	st := testStatus()
	refused, err := validateView(protocol.RenderResult{Widgets: ws}, st)
	if err != nil {
		t.Fatalf("invalid view: %v", err)
	}
	c.Refused = refused
	if c.Role == "" {
		c.Role = manifest.RoleAdmin
	}
	return string(renderWidgets(st, ws, c))
}

func wantIn(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in:\n%s", w, out)
		}
	}
}

func wantNotIn(t *testing.T, out string, nots ...string) {
	t.Helper()
	for _, w := range nots {
		if strings.Contains(out, w) {
			t.Errorf("unexpected %q in:\n%s", w, out)
		}
	}
}

func TestTypedTableHTML(t *testing.T) {
	half := 0.5
	w := typedW([]protocol.Column{
		{Label: "Name", Priority: "title"}, {Label: "State"}, {Label: "Latency", Align: "end", Mono: true}, {Label: "Note <i>", Wrap: true, Priority: "low"},
	},
		[]protocol.Cell{{Text: "web", Href: "trinetra:core/container?name=web"}, {Text: "up", Badge: true, Tone: "ok"}, {Text: "50%", Meter: &half}, {Empty: true}},
		[]protocol.Cell{{Text: "<db>", Href: "https://example.com/db"}, {Text: "slow", Tone: "warn"}, {Text: ""}, txt("see <b>log</b>")},
	)
	out := render15(t, widgetCtx{}, w)
	wantIn(t, out,
		`<table class="cards">`,
		`<td class="card-title"><a href="/monitoring?container=web">web</a></td>`,
		`<td data-label="State"><span class="badge ok">up</span></td>`,
		`<td class="num mono" data-label="Latency"><div class="meter"><div class="bar"><i style="width:50%"></i></div><span class="pct">50%</span></div></td>`,
		`<td class="pw-wrap pw-low" data-label="Note &lt;i&gt;"><span class="note mono">-</span></td>`,
		`<details class="pw-more"><summary>More</summary><dl class="kv"><dt>Note &lt;i&gt;</dt><dd><span class="note mono">-</span></dd></dl></details>`,
		`<a href="https://example.com/db" target="_blank" rel="noopener noreferrer nofollow" title="example.com">&lt;db&gt;<span class="pw-ext" aria-hidden="true">↗</span></a>`,
		`<span class="tone-warn">slow</span>`,
		`<td class="num mono" data-label="Latency"><span class="note mono">-</span></td>`,
		`<dd>see &lt;b&gt;log&lt;/b&gt;</dd>`,
		`<th class="num">Latency</th>`,
	)
	wantNotIn(t, out, `<a href="/monitoring?container=web" target`, `card-title" data-label`, "<b>log</b>")
	if regexp.MustCompile(`<td class="card-title"[^>]*data-label`).MatchString(out) {
		t.Error("title cell carries a data-label")
	}

	nodeOut := render15(t, widgetCtx{NodePrefix: "/n/abc"}, w)
	wantIn(t, nodeOut, `<a href="/n/abc/monitoring?container=web">web</a>`)

	scroll := w
	tbl := *w.Table
	tbl.Layout = "scroll"
	scroll.Table = &tbl
	sout := render15(t, widgetCtx{}, scroll)
	wantIn(t, sout, `<div class="plugin-table-wrap pw-scroll-hint"><table>`)
	wantNotIn(t, sout, `class="cards"`, "pw-more")

	first := render15(t, widgetCtx{}, typedW(cols("A", "B"), []protocol.Cell{txt("x"), txt("y")}))
	wantIn(t, first, `<td class="card-title">x</td><td data-label="B">y</td>`)
	wantNotIn(t, first, "pw-more")
}

func TestTypedTableRowActionsRender(t *testing.T) {
	w := typedW(cols("Name"), []protocol.Cell{txt("web")}, []protocol.Cell{txt("db")})
	w.Table.RowActions = [][]string{{"restart"}, {}}
	w.Table.RowTargets = []string{"web", "db"}
	out := render15(t, widgetCtx{CSRF: "tok"}, w)
	wantIn(t, out, `<td class="pw-row-actions"><a class="btn ghost pw-open" href="/plugins/confirm?action=restart&amp;plugin=demo&amp;target=web" data-plugin-confirm`)
}

func TestLegacyTableGetsCardsOnly(t *testing.T) {
	w := protocol.Widget{Kind: protocol.WidgetTable, Title: "Jobs", Table: &protocol.TableWidget{
		Columns: []string{"Name", "<State>"}, Rows: [][]string{{"web", "up & ok"}, {"db", "down"}},
		RowActions: [][]string{{"restart"}, {}}, RowTargets: []string{"web", "db"},
	}}
	out := render15(t, widgetCtx{CSRF: "tok"}, w)
	want, err := os.ReadFile("testdata/pw15/legacy_table.html")
	if err != nil {
		t.Fatal(err)
	}
	if out != strings.TrimRight(string(want), "\n") {
		t.Errorf("legacy table:\n got %s\nwant %s", out, want)
	}
	wantIn(t, out, `<table class="cards">`, `<td data-label="&lt;State&gt;">up &amp; ok</td>`)

	ragged := render15(t, widgetCtx{}, protocol.Widget{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"a"}, Rows: [][]string{{"1", "2"}, {}}}})
	wantIn(t, ragged, `<td data-label="a">1</td><td>2</td>`)
}

func TestCodeTextHasCopy(t *testing.T) {
	code := "\nif a < b && c {\n\treturn \"x\"\n}"
	out := render15(t, widgetCtx{}, protocol.Widget{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: code, Format: "code"}})
	wantIn(t, out, `<div class="pw-code-wrap"><pre class="pw-code mono">`+"\n\n"+`if a &lt; b &amp;&amp; c {`+"\n\treturn &#34;x&#34;\n}</pre>"+`<button class="btn ghost pw-copy" type="button" data-copy>Copy</button></div>`)
	plain := render15(t, widgetCtx{}, protocol.Widget{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "<b>x</b>"}})
	wantIn(t, plain, `<div class="pw-text pw-plain">&lt;b&gt;x&lt;/b&gt;</div>`)
	wantNotIn(t, plain, "data-copy")
}

func TestVariantAndGroup(t *testing.T) {
	bare := statW("1")
	bare.Variant, bare.Title = "bare", "Bare"
	out := render15(t, widgetCtx{}, bare)
	wantIn(t, out, `<div class="plugin-widget pw-bare pw-stat">`)
	wantNotIn(t, out, "panel")

	compact := statW("2")
	compact.Variant = "compact"
	wantIn(t, render15(t, widgetCtx{}, compact), `<div class="panel plugin-widget pw-compact pw-stat">`)

	a1, a2, b := statW("1"), statW("2"), statW("3")
	a1.Title, a1.Group = "First", "a"
	a2.Title, a2.Group = "Second", "a"
	b.Title = "Third"
	out = render15(t, widgetCtx{}, a1, a2, b)
	if n := strings.Count(out, `class="panel`); n != 2 {
		t.Errorf("want 2 panels, got %d:\n%s", n, out)
	}
	wantIn(t, out,
		`<div class="panel plugin-widget pw-group"><div class="head"><span class="eyebrow">First</span></div><div class="pw-member pw-stat">`,
		`<div class="pw-member pw-stat"><div class="pw-subhead">Second</div>`,
		`<div class="panel plugin-widget pw-stat"><div class="head"><span class="eyebrow">Third</span></div>`,
	)

	c1, c2, c3 := statW("1"), statW("2"), statW("3")
	c1.Group, c2.Group, c3.Group = "a", "b", "a"
	if n := strings.Count(render15(t, widgetCtx{}, c1, c2, c3), `class="panel`); n != 3 {
		t.Errorf("non-consecutive groups merged: %d panels", n)
	}

	r1, r2 := statW("1"), statW("2")
	r1.Group, r2.Group = "a", "a"
	bad := statW("x")
	bad.Group, bad.Title = "a", "x\u202e"
	out = render15(t, widgetCtx{}, r1, bad, r2)
	if n := strings.Count(out, `class="panel`); n != 3 {
		t.Errorf("a refused widget should split its group: %d panels\n%s", n, out)
	}
}

func TestTitleDedupe(t *testing.T) {
	w := statW("1")
	w.Title = "Capacity Forecast"
	out := render15(t, widgetCtx{SlotTitle: "Capacity forecast", PluginName: "Demo"}, w)
	wantNotIn(t, out, `class="head"`, "Capacity")

	w.Title = "demo"
	wantNotIn(t, render15(t, widgetCtx{SlotTitle: "Other", PluginName: "Demo"}, w), `class="head"`)

	w.Title = "Disks"
	wantIn(t, render15(t, widgetCtx{SlotTitle: "Other", PluginName: "Demo"}, w), `<span class="eyebrow">Disks</span>`)

	a, b := statW("1"), statW("2")
	a.Group, b.Group = "g", "g"
	a.Title, b.Title = "Demo", "Detail"
	out = render15(t, widgetCtx{PluginName: "Demo"}, a, b)
	wantNotIn(t, out, `class="head"`)
	wantIn(t, out, `<div class="pw-subhead">Detail</div>`)
}

func TestRenderSlotDedupesSlotTitleAndPluginName(t *testing.T) {
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetStat, Title: "demo", Stat: &protocol.StatWidget{Value: "1"}},
			{Kind: protocol.WidgetStat, Title: "DEMO PLUGIN", Stat: &protocol.StatWidget{Value: "2"}},
			{Kind: protocol.WidgetStat, Title: "Kept", Stat: &protocol.StatWidget{Value: "3"}},
		}}, nil
	}
	out := renderWith(t, m, slotReq("main"))
	if n := strings.Count(out, `class="head"`); n != 1 {
		t.Errorf("want only the Kept title, got %d heads:\n%s", n, out)
	}
	wantIn(t, out, `<span class="eyebrow">Kept</span>`)
}

func TestStatToneOnlyOnNumbers(t *testing.T) {
	none := statW("None")
	none.Stat.Tone = "ok"
	wantNotIn(t, render15(t, widgetCtx{}, none), "tone-")

	three := statW("3")
	three.Stat.Tone = "crit"
	wantIn(t, render15(t, widgetCtx{}, three), `<div class="pw-stat-val tone-crit"><span class="val">3</span>`)

	linked := statW("None")
	linked.Stat.Href = "trinetra:settings"
	internal := render15(t, widgetCtx{NodePrefix: "/n/abc"}, linked)
	wantIn(t, internal, `<div class="pw-stat-val"><a href="/integrations/demo"><span class="val">None</span></a>`)
	wantNotIn(t, internal, "pw-link-host")

	ext := statW("7")
	ext.Stat.Href, ext.Stat.Unit = "https://example.com/x", "%"
	wantIn(t, render15(t, widgetCtx{}, ext), `<a href="https://example.com/x" target="_blank" rel="noopener noreferrer nofollow" title="example.com"><span class="val">7</span> <span class="unit mono">%</span><span class="note pw-link-host">example.com</span></a>`)
}

func TestInternalLinkWidgetRenders(t *testing.T) {
	w := linkW("", protocol.Link{Label: "Alerts", URL: "trinetra:core/alerts"}, protocol.Link{Label: "Docs", URL: "https://example.com/d"})
	out := render15(t, widgetCtx{NodePrefix: "/n/abc"}, w)
	wantIn(t, out,
		`<a class="btn" href="/n/abc/alerts">Alerts</a>`,
		`<a class="btn" href="https://example.com/d" target="_blank" rel="noopener noreferrer nofollow">Docs<span class="note pw-link-host">example.com</span></a>`,
	)
}

func TestRefusalWording(t *testing.T) {
	title := statW("1")
	title.Title = "x\u202e"
	cell := typedW(cols("a"), []protocol.Cell{txt("a\u0085")})
	label := linkW("", protocol.Link{Label: "a\u061c", URL: "https://example.com"})
	link := linkW("", protocol.Link{Label: "a", URL: "javascript:alert(1)"})
	href := typedW(cols("a"), []protocol.Cell{{Text: "x", Href: "trinetra:core/users"}})
	for _, c := range []struct {
		name  string
		w     protocol.Widget
		want  string
		wrong string
	}{
		{"title", title, "this widget was refused: its title has a bidi or C1 control character", "link was refused"},
		{"cell", cell, "this widget was refused: cell 0,0: text has a bidi or C1 control character", "link was refused"},
		{"link label", label, "this widget was refused: link 0: label has a bidi or C1 control character", "link was refused"},
		{"link url", link, "this link was refused: link 0:", "widget was refused"},
		{"cell href", href, "this link was refused: cell 0,0:", "widget was refused"},
	} {
		out := render15(t, widgetCtx{}, c.w)
		if !strings.Contains(out, c.want) || strings.Contains(out, c.wrong) {
			t.Errorf("%s: %s", c.name, out)
		}
	}
}
