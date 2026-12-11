package pluginsdk_test

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestHandleRowsRoundTrip(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	var got pluginsdk.RowsRequest
	p.HandleRows("cost", func(ctx context.Context, req pluginsdk.RowsRequest) (map[string]protocol.Cell, error) {
		got = req
		return map[string]protocol.Cell{"n1": pluginsdk.TextCell("12 EUR")}, nil
	})
	h.Start(p)
	out, err := h.RenderRows("cost", []protocol.RowRef{{Key: "n1"}, {Key: "n2"}}, manifest.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Cells, map[string]protocol.Cell{"n1": {Text: "12 EUR"}}) {
		t.Fatalf("cells %+v", out.Cells)
	}
	if got.SlotID != "cost" || got.Role != manifest.RoleViewer || len(got.Rows) != 2 {
		t.Fatalf("request %+v", got)
	}
}

func TestHandleSlotState(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleSlotState("page", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, string, error) {
		return nil, "unconfigured", nil
	})
	p.HandleSlot("plain", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return []pluginsdk.Widget{pluginsdk.Text("", "x")}, nil
	})
	h.Start(p)
	out, err := h.Render("page", protocol.SlotContext{})
	if err != nil || out.State != "unconfigured" || len(out.Widgets) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	out, err = h.Render("plain", protocol.SlotContext{})
	if err != nil || out.State != "" || len(out.Widgets) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestTypedConstructors(t *testing.T) {
	cols := []protocol.Column{pluginsdk.Col("Name"), pluginsdk.Col("Use")}
	cells := [][]protocol.Cell{
		{pluginsdk.LinkCell("web", pluginsdk.RefCore("container", "name", "web")), pluginsdk.MeterCell("50%", 0.5, "warn")},
		{pluginsdk.BadgeCell("up", "ok"), pluginsdk.EmptyCell()},
	}
	w := pluginsdk.TypedTable("T", cols, cells)
	b, err := json.Marshal(w)
	want := `{"kind":"table","title":"T","table":{"cols":[{"label":"Name"},{"label":"Use"}],"cells":[[{"text":"web","href":"trinetra:core/container?name=web"},{"text":"50%","tone":"warn","meter":0.5}],[{"text":"up","tone":"ok","badge":true},{"empty":true}]]}}`
	if err != nil || string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	if c := pluginsdk.TextCell("a"); c != (protocol.Cell{Text: "a"}) {
		t.Errorf("text cell %+v", c)
	}
	for _, c := range cells[0][1:] {
		if err := c.Valid(false); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	code := pluginsdk.Code("Snippet", "curl -s x")
	if code.Kind != protocol.WidgetText || code.Text.Format != "code" || code.Text.Text != "curl -s x" || code.Title != "Snippet" {
		t.Errorf("code %+v", code)
	}
	if v := pluginsdk.Compact(pluginsdk.Text("", "x")).Variant; v != "compact" {
		t.Errorf("compact %q", v)
	}
	if v := pluginsdk.Bare(pluginsdk.Text("", "x")).Variant; v != "bare" {
		t.Errorf("bare %q", v)
	}
	in := []protocol.Widget{pluginsdk.Stat("a", "1", ""), pluginsdk.Text("b", "x")}
	g := pluginsdk.Grouped("c1", in...)
	if len(g) != 2 || g[0].Group != "c1" || g[1].Group != "c1" || in[0].Group != "" {
		t.Errorf("grouped %+v (input %+v)", g, in)
	}
}

func TestRefs(t *testing.T) {
	if r := pluginsdk.RefSettings(); r != "trinetra:settings" {
		t.Errorf("settings %q", r)
	}
	if r := pluginsdk.RefPageParam("checks", "check", "a b&c"); r != "trinetra:page/checks?check=a+b%26c" {
		t.Errorf("RefPageParam = %q", r)
	}
	if r := pluginsdk.RefPage("checks"); r != "trinetra:page/checks" {
		t.Errorf("page %q", r)
	}
	cases := map[string]string{
		pluginsdk.RefCore("alerts"):                   "trinetra:core/alerts",
		pluginsdk.RefCore("container", "name", "web"): "trinetra:core/container?name=web",
		pluginsdk.RefCore("alert", "key", "a&x=1"):    "trinetra:core/alert?key=a%26x%3D1",
		pluginsdk.RefCore("alert", "key", "a/b c"):    "trinetra:core/alert?key=a%2Fb+c",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	ref := pluginsdk.RefCore("alert", "key", "a&x=1?#%")
	_, q, _ := strings.Cut(ref, "?")
	v, err := url.ParseQuery(q)
	if err != nil || len(v) != 1 || len(v["key"]) != 1 || v.Get("key") != "a&x=1?#%" {
		t.Fatalf("round trip %q: %v %v", ref, v, err)
	}
}
