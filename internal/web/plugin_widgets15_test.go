package web

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func typedW(cols []protocol.Column, cells ...[]protocol.Cell) protocol.Widget {
	return protocol.Widget{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Cols: cols, Cells: cells}}
}

func cols(labels ...string) []protocol.Column {
	out := make([]protocol.Column, len(labels))
	for i, l := range labels {
		out[i] = protocol.Column{Label: l}
	}
	return out
}

func txt(s string) protocol.Cell { return protocol.Cell{Text: s} }

func TestValidateView15(t *testing.T) {
	st := testStatus()
	meter := 0.5
	bad := 1.5
	mod := func(w protocol.Widget, f func(*protocol.Widget)) protocol.Widget { f(&w); return w }
	okTable := func() protocol.Widget {
		return typedW([]protocol.Column{{Label: "Name", Priority: "title", Align: "start", Width: "wide", Mono: true, Wrap: true}, {Label: "Use", Align: "end", Width: "narrow", Priority: "low"}},
			[]protocol.Cell{txt("web"), {Text: "62%", Meter: &meter, Tone: "warn"}},
			[]protocol.Cell{{Text: "db", Badge: true, Tone: "muted", Href: "trinetra:core/container?name=db"}, {Empty: true}})
	}
	valid := []struct {
		name string
		w    protocol.Widget
	}{
		{"typed table", okTable()},
		{"scroll layout", mod(okTable(), func(w *protocol.Widget) { w.Table.Layout = "scroll" })},
		{"legacy scroll layout", mod(protocol.Widget{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"a"}, Rows: [][]string{{"1"}}}}, func(w *protocol.Widget) { w.Table.Layout = "scroll" })},
		{"code text", protocol.Widget{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "x := 1", Format: "code"}}},
		{"compact grouped", mod(statW("1"), func(w *protocol.Widget) { w.Variant = "compact"; w.Group = "c-0" })},
		{"bare", mod(statW("1"), func(w *protocol.Widget) { w.Variant = "bare" })},
		{"group 32 bytes", mod(statW("1"), func(w *protocol.Widget) { w.Group = strings.Repeat("a", 32) })},
		{"stat href", mod(statW("1"), func(w *protocol.Widget) { w.Stat.Href = "trinetra:core/alerts" })},
		{"internal link widget", linkW("", protocol.Link{Label: "Settings", URL: "trinetra:settings"})},
		{"12 cols", typedW(cols(strings.Split("a b c d e f g h i j k l", " ")...))},
		{"500 rows", typedW(cols("a"), make([][]protocol.Cell, protocol.MaxTableRows)...)},
	}
	for i := range valid[len(valid)-1].w.Table.Cells {
		valid[len(valid)-1].w.Table.Cells[i] = []protocol.Cell{txt("x")}
	}
	for _, c := range valid {
		refused, err := validateView(protocol.RenderResult{Widgets: []protocol.Widget{c.w}}, st)
		if err != nil || len(refused) != 0 {
			t.Errorf("%s: %v %v", c.name, refused, err)
		}
	}

	tooManyRows := typedW(cols("a"), make([][]protocol.Cell, protocol.MaxTableRows+1)...)
	for i := range tooManyRows.Table.Cells {
		tooManyRows.Table.Cells[i] = []protocol.Cell{txt("x")}
	}
	invalid := []struct {
		name string
		w    protocol.Widget
	}{
		{"both pairs", mod(okTable(), func(w *protocol.Widget) { w.Table.Columns = []string{"a", "b"} })},
		{"both pairs rows", mod(okTable(), func(w *protocol.Widget) { w.Table.Rows = [][]string{{"a", "b"}} })},
		{"short row", typedW(cols("a", "b"), []protocol.Cell{txt("1")})},
		{"long row", typedW(cols("a"), []protocol.Cell{txt("1"), txt("2")})},
		{"cells without cols", typedW(nil, []protocol.Cell{txt("1")})},
		{"two titles", typedW([]protocol.Column{{Label: "a", Priority: "title"}, {Label: "b", Priority: "title"}})},
		{"bad priority", typedW([]protocol.Column{{Label: "a", Priority: "high"}})},
		{"layout grid", mod(okTable(), func(w *protocol.Widget) { w.Table.Layout = "grid" })},
		{"align left", typedW([]protocol.Column{{Label: "a", Align: "left"}})},
		{"bad width", typedW([]protocol.Column{{Label: "a", Width: "huge"}})},
		{"13 cols", typedW(cols(strings.Split("a b c d e f g h i j k l m", " ")...))},
		{"501 rows", tooManyRows},
		{"long label", typedW(cols(strings.Repeat("x", protocol.MaxWidgetString+1)))},
		{"long cell", typedW(cols("a"), []protocol.Cell{txt(strings.Repeat("x", protocol.MaxWidgetString+1))})},
		{"long href", typedW(cols("a"), []protocol.Cell{{Text: "x", Href: "https://example.com/" + strings.Repeat("x", protocol.MaxWidgetString)}})},
		{"meter out of range", typedW(cols("a"), []protocol.Cell{{Meter: &bad}})},
		{"empty with text", typedW(cols("a"), []protocol.Cell{{Empty: true, Text: "x"}})},
		{"bad cell tone", typedW(cols("a"), []protocol.Cell{{Text: "x", Tone: "purple"}})},
		{"variant tiny", mod(statW("1"), func(w *protocol.Widget) { w.Variant = "tiny" })},
		{"group space", mod(statW("1"), func(w *protocol.Widget) { w.Group = "A B" })},
		{"group upper", mod(statW("1"), func(w *protocol.Widget) { w.Group = "Ab" })},
		{"group 33 bytes", mod(statW("1"), func(w *protocol.Widget) { w.Group = strings.Repeat("a", 33) })},
		{"text format html", protocol.Widget{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "x", Format: "html"}}},
	}
	for _, c := range invalid {
		if _, err := validateView(protocol.RenderResult{Widgets: []protocol.Widget{c.w}}, st); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	if _, err := validateView(protocol.RenderResult{State: "broken"}, st); err == nil {
		t.Error("state broken accepted")
	}
	if _, err := validateView(protocol.RenderResult{State: "unconfigured"}, st); err != nil {
		t.Errorf("state unconfigured: %v", err)
	}

	refusedCases := []struct {
		name, reason string
		w            protocol.Widget
	}{
		{"cell href users", "", typedW(cols("a"), []protocol.Cell{{Text: "x", Href: "trinetra:core/users"}})},
		{"cell href javascript", "", typedW(cols("a"), []protocol.Cell{{Text: "x", Href: "javascript:alert(1)"}})},
		{"stat href", "", mod(statW("1"), func(w *protocol.Widget) { w.Stat.Href = "/logout" })},
		{"link page undeclared", "", linkW("", protocol.Link{Label: "a", URL: "trinetra:page/nope"})},
		{"cell bidi", "bidi", typedW(cols("a"), []protocol.Cell{txt("abc‮def")})},
		{"title bidi", "bidi", mod(statW("1"), func(w *protocol.Widget) { w.Title = "x‮" })},
		{"label bidi", "bidi", typedW(cols("a‮"))},
		{"cell C1", "bidi", typedW(cols("a"), []protocol.Cell{txt("a\u0085")})},
	}
	for _, c := range refusedCases {
		ws := []protocol.Widget{statW("1"), c.w, statW("2")}
		refused, err := validateView(protocol.RenderResult{Widgets: ws}, st)
		if err != nil {
			t.Errorf("%s: view failed: %v", c.name, err)
			continue
		}
		why, ok := refused[1]
		if !ok || len(refused) != 1 || !strings.Contains(why.Why, c.reason) {
			t.Errorf("%s: refused %v", c.name, refused)
		}
	}
}

func TestTypedTableRowActions(t *testing.T) {
	st := testStatus()
	w := typedW(cols("a"), []protocol.Cell{txt("web")}, []protocol.Cell{txt("db")})
	w.Table.RowActions = [][]string{{"restart"}, {"restart"}}
	w.Table.RowTargets = []string{"web", "db"}
	if _, err := validateView(protocol.RenderResult{Widgets: []protocol.Widget{w}}, st); err != nil {
		t.Errorf("typed row actions refused: %v", err)
	}
	for name, f := range map[string]func(*protocol.TableWidget){
		"count mismatch": func(t *protocol.TableWidget) { t.RowTargets = []string{"web"}; t.RowActions = [][]string{{"restart"}} },
		"bad target":     func(t *protocol.TableWidget) { t.RowTargets[1] = " db" },
		"undeclared":     func(t *protocol.TableWidget) { t.RowActions[0] = []string{"nope"} },
		"too many": func(t *protocol.TableWidget) {
			t.RowActions[0] = []string{"restart", "restart", "restart", "restart", "restart"}
		},
	} {
		c := typedW(cols("a"), []protocol.Cell{txt("web")}, []protocol.Cell{txt("db")})
		c.Table.RowActions = [][]string{{"restart"}, {"restart"}}
		c.Table.RowTargets = []string{"web", "db"}
		f(c.Table)
		if _, err := validateView(protocol.RenderResult{Widgets: []protocol.Widget{c}}, st); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
