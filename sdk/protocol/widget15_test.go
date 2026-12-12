package protocol

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestCellValid(t *testing.T) {
	half, two, nan, neg, zero, one := 0.5, 2.0, math.NaN(), -0.1, 0.0, 1.0
	cases := []struct {
		c   Cell
		row bool
		ok  bool
	}{
		{Cell{Text: "ok", Tone: "ok", Badge: true}, false, true},
		{Cell{Empty: true}, true, true},
		{Cell{Empty: true, Text: "x"}, false, false},
		{Cell{Empty: true, Tone: "ok"}, false, false},
		{Cell{Empty: true, Badge: true}, true, false},
		{Cell{Empty: true, Href: "trinetra:settings"}, true, false},
		{Cell{Empty: true, Meter: &half}, false, false},
		{Cell{Text: "62%", Meter: &half}, false, true},
		{Cell{Meter: &zero}, false, true},
		{Cell{Meter: &one}, false, true},
		{Cell{Meter: &two}, false, false},
		{Cell{Meter: &neg}, false, false},
		{Cell{Meter: &nan}, false, false},
		{Cell{Text: "62%", Meter: &half}, true, false},
		{Cell{Text: strings.Repeat("a", 120)}, true, true},
		{Cell{Text: strings.Repeat("a", 121)}, true, false},
		{Cell{Text: strings.Repeat("a", 121)}, false, true},
		{Cell{Text: "x", Tone: "purple"}, false, false},
		{Cell{Text: "x", Tone: "muted"}, true, true},
		{Cell{Text: "x", Tone: "warn"}, true, true},
		{Cell{Text: "x", Tone: "crit"}, true, true},
		{Cell{}, true, true},
	}
	for i, c := range cases {
		if err := c.c.Valid(c.row); (err == nil) != c.ok {
			t.Errorf("case %d %+v row=%v: err %v, want ok=%v", i, c.c, c.row, err, c.ok)
		}
	}
}

func TestValidRowKey(t *testing.T) {
	for _, s := range []string{"web", "a b", "1234:567890", strings.Repeat("a", 200), "~"} {
		if !ValidRowKey(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", " a", "a ", "a  b", "naïve", strings.Repeat("a", 201), "a\tb", "a\x7f"} {
		if ValidRowKey(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func Test14WidgetJSONUnchanged(t *testing.T) {
	table := Widget{Kind: WidgetTable, Title: "t", Table: &TableWidget{Columns: []string{"A"}, Rows: [][]string{{"1"}}}}
	b, err := json.Marshal(table)
	if err != nil || string(b) != `{"kind":"table","title":"t","table":{"columns":["A"],"rows":[["1"]]}}` {
		t.Errorf("table: %s %v", b, err)
	}
	text := Widget{Kind: WidgetText, Text: &TextWidget{Text: "hi", Format: "lite"}}
	b, err = json.Marshal(text)
	if err != nil || string(b) != `{"kind":"text","text":{"text":"hi","format":"lite"}}` {
		t.Errorf("text: %s %v", b, err)
	}
	stat := Widget{Kind: WidgetStat, Stat: &StatWidget{Value: "3", Tone: "ok"}}
	b, err = json.Marshal(stat)
	if err != nil || string(b) != `{"kind":"stat","stat":{"value":"3","tone":"ok"}}` {
		t.Errorf("stat: %s %v", b, err)
	}
	b, err = json.Marshal(RenderResult{Widgets: []Widget{}})
	if err != nil || string(b) != `{"widgets":[]}` {
		t.Errorf("render result: %s %v", b, err)
	}
}

func TestWidget15JSON(t *testing.T) {
	half := 0.5
	w := Widget{
		Kind:    WidgetTable,
		Variant: "compact",
		Group:   "c1",
		Table: &TableWidget{
			Cols:   []Column{{Label: "Name", Priority: "title"}, {Label: "Use", Align: "end", Width: "narrow", Wrap: true, Mono: true}},
			Cells:  [][]Cell{{{Text: "web", Href: "trinetra:core/container?name=web"}, {Text: "50%", Tone: "warn", Meter: &half}}, {{Empty: true}, {Text: "up", Tone: "ok", Badge: true}}},
			Layout: "scroll",
		},
	}
	b, err := json.Marshal(w)
	want := `{"kind":"table","table":{"cols":[{"label":"Name","priority":"title"},{"label":"Use","align":"end","width":"narrow","wrap":true,"mono":true}],` +
		`"cells":[[{"text":"web","href":"trinetra:core/container?name=web"},{"text":"50%","tone":"warn","meter":0.5}],[{"empty":true},{"text":"up","tone":"ok","badge":true}]],"layout":"scroll"},` +
		`"variant":"compact","group":"c1"}`
	if err != nil || string(b) != want {
		t.Fatalf("got  %s\nwant %s %v", b, want, err)
	}
	var out Widget
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(out, w) {
		t.Fatalf("round trip %+v %v", out, err)
	}
	b, _ = json.Marshal(StatWidget{Value: "4", Href: "trinetra:core/alerts"})
	if string(b) != `{"value":"4","href":"trinetra:core/alerts"}` {
		t.Errorf("stat href: %s", b)
	}
	b, _ = json.Marshal(RenderResult{Widgets: nil, State: "unconfigured"})
	if string(b) != `{"widgets":null,"state":"unconfigured"}` {
		t.Errorf("state: %s", b)
	}
}

func TestRowsWire(t *testing.T) {
	req := RowsRequest{Slot: manifest.SlotContainerColumn, SlotID: "cost", Node: "n1", Rows: []RowRef{{Key: "web", State: "running"}, {Key: "12:345", Name: "nginx", Origin: "a,b"}}, Role: manifest.RoleViewer}
	b, err := json.Marshal(req)
	want := `{"slot":"container.column","slot_id":"cost","node":"n1","rows":[{"key":"web","state":"running"},{"key":"12:345","name":"nginx","origin":"a,b"}],"role":"viewer"}`
	if err != nil || string(b) != want {
		t.Fatalf("got  %s\nwant %s %v", b, want, err)
	}
	b, _ = json.Marshal(RowsResult{Cells: map[string]Cell{"web": {Text: "$3"}}})
	if string(b) != `{"cells":{"web":{"text":"$3"}}}` {
		t.Errorf("result: %s", b)
	}
}

func TestRowLimits(t *testing.T) {
	if CallRenderRows != "RenderRows" || RenderRowsTimeout != time.Second {
		t.Errorf("call %q %v", CallRenderRows, RenderRowsTimeout)
	}
	if MaxHookRows != 500 || MaxRowKey != 200 || MaxRowCellText != 120 || MaxStatTileValue != 12 || MaxGroupID != 32 {
		t.Errorf("limits %d %d %d %d %d", MaxHookRows, MaxRowKey, MaxRowCellText, MaxStatTileValue, MaxGroupID)
	}
}

func TestCheckRowsResult(t *testing.T) {
	half := 0.5
	req := RowsRequest{Slot: manifest.SlotContainerColumn, SlotID: "c", Rows: []RowRef{{Key: "a"}, {Key: "b"}}}
	ok := []RowsResult{
		{},
		{Cells: map[string]Cell{}},
		{Cells: map[string]Cell{"a": {Text: "1"}}},
		{Cells: map[string]Cell{"a": {Text: "1", Tone: "ok", Badge: true}, "b": {Empty: true}}},
	}
	for i, r := range ok {
		if err := CheckRowsResult(req, r); err != nil {
			t.Errorf("ok %d: %v", i, err)
		}
	}
	bad := []RowsResult{
		{Cells: map[string]Cell{"z": {Text: "1"}}},
		{Cells: map[string]Cell{"a": {Text: strings.Repeat("x", 121)}}},
		{Cells: map[string]Cell{"a": {Text: "50%", Meter: &half}}},
		{Cells: map[string]Cell{"a": {Text: "x", Tone: "pink"}}},
	}
	for i, r := range bad {
		if err := CheckRowsResult(req, r); err == nil {
			t.Errorf("bad %d accepted", i)
		}
	}
	big := RowsRequest{}
	cells := map[string]Cell{}
	for i := 0; i < MaxHookRows+1; i++ {
		k := strconv.Itoa(i)
		big.Rows = append(big.Rows, RowRef{Key: k})
		cells[k] = Cell{Text: "1"}
	}
	if len(cells) != MaxHookRows+1 {
		t.Fatalf("setup %d", len(cells))
	}
	if err := CheckRowsResult(big, RowsResult{Cells: cells}); err == nil {
		t.Error("501 cells accepted")
	}
}

func TestRowCellErrorsNameTheRowCell(t *testing.T) {
	long := Cell{Text: strings.Repeat("x", MaxRowCellText+1)}
	if err := long.Valid(true); err == nil || !strings.Contains(err.Error(), "row cell") {
		t.Errorf("valid: %v", err)
	}
	req := RowsRequest{Rows: []RowRef{{Key: "a"}}}
	if err := CheckRowsResult(req, RowsResult{Cells: map[string]Cell{"a": long}}); err == nil || !strings.Contains(err.Error(), "row cell") {
		t.Errorf("check: %v", err)
	}
}

func TestUnrequestedKeyIsTruncated(t *testing.T) {
	key := strings.Repeat("k", 100000)
	err := CheckRowsResult(RowsRequest{}, RowsResult{Cells: map[string]Cell{key: {Text: "1"}}})
	if err == nil || !strings.Contains(err.Error(), "unrequested key") || len(err.Error()) > 100 {
		t.Fatalf("%.120v", err)
	}
}

func TestLegacyTableEmptyRowsEncoding(t *testing.T) {
	w := Widget{Kind: WidgetTable, Table: &TableWidget{Columns: []string{"A"}, Rows: [][]string{}}}
	b, err := json.Marshal(w)
	if err != nil || string(b) != `{"kind":"table","table":{"columns":["A"]}}` {
		t.Fatalf("encode: %s %v", b, err)
	}
	var back Widget
	if err := json.Unmarshal(b, &back); err != nil || back.Table == nil || back.Table.Rows != nil || !reflect.DeepEqual(back.Table.Columns, []string{"A"}) {
		t.Fatalf("decode: %+v %v", back.Table, err)
	}
}
