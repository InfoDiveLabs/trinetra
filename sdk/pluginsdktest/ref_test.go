package pluginsdktest

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFakeChecksCellAndStatHrefs(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var href atomic.Value
	p.HandleSlot("cell", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.TypedTable("", []protocol.Column{pluginsdk.Col("A")},
			[][]protocol.Cell{{pluginsdk.LinkCell("x", href.Load().(string))}})}, nil
	})
	p.HandleSlot("stat", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		w := pluginsdk.Stat("", "1", "")
		w.Stat.Href = href.Load().(string)
		return []protocol.Widget{w}, nil
	})
	p.HandleRows("col", func(context.Context, pluginsdk.RowsRequest) (map[string]protocol.Cell, error) {
		return map[string]protocol.Cell{"a": pluginsdk.LinkCell("x", href.Load().(string))}, nil
	})
	h.Start(p)
	for _, c := range []struct {
		href string
		ok   bool
	}{
		{"trinetra:core/container?name=web 1", true},
		{"https://example.com/x", true},
		{"trinetra:core/users", false},
		{"javascript:alert(1)", false},
		{"/logout", false},
	} {
		href.Store(c.href)
		for _, slot := range []string{"cell", "stat"} {
			if _, err := h.Render(slot, protocol.SlotContext{}); (err == nil) != c.ok {
				t.Errorf("%s %q: err %v, want ok %v", slot, c.href, err, c.ok)
			}
		}
		if _, err := h.RenderRows("col", []protocol.RowRef{{Key: "a"}}, manifest.RoleAdmin); (err == nil) != c.ok {
			t.Errorf("rows %q: err %v, want ok %v", c.href, err, c.ok)
		}
	}
}

func TestFakePageRefNeedsDeclaredPage(t *testing.T) {
	h := New(t, "probe", nil, nil)
	h.SetManifest(manifest.Manifest{ID: "probe", Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "checks"}}}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var cur atomic.Value
	p.HandleSlot("s", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Link("", "", protocol.Link{Label: "a", URL: cur.Load().(string)})}, nil
	})
	h.Start(p)
	cur.Store(pluginsdk.RefPage("checks"))
	if _, err := h.Render("s", protocol.SlotContext{}); err != nil {
		t.Errorf("declared page refused: %v", err)
	}
	cur.Store(pluginsdk.RefPage("other"))
	if _, err := h.Render("s", protocol.SlotContext{}); err == nil {
		t.Error("undeclared page accepted")
	}
}

func TestFakePageRefParamParity(t *testing.T) {
	h := New(t, "probe", nil, nil)
	h.SetManifest(manifest.Manifest{ID: "probe", Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "checks"}}}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var cur atomic.Value
	var seen atomic.Value
	p.HandleSlot("checks", func(_ context.Context, r protocol.SlotRequest) ([]protocol.Widget, error) {
		seen.Store(r.Context.Params)
		return []protocol.Widget{pluginsdk.Link("", "", protocol.Link{Label: "a", URL: cur.Load().(string)})}, nil
	})
	h.Start(p)
	for _, c := range []struct {
		ref string
		ok  bool
	}{
		{pluginsdk.RefPageParam("checks", "check", "db 1"), true},
		{"trinetra:page/checks?check=db1", true},
		{"trinetra:page/checks?check=a&b=c", false},
		{"trinetra:page/checks?check=", false},
		{"trinetra:page/checks?Check=a", false},
		{"trinetra:page/checks?check=a#x", false},
		{"trinetra:page/other?check=a", false},
	} {
		cur.Store(c.ref)
		if _, err := h.Render("checks", protocol.SlotContext{}); (err == nil) != c.ok {
			t.Errorf("%q: err %v, want ok %v", c.ref, err, c.ok)
		}
	}
	cur.Store(pluginsdk.RefPage("checks"))
	if _, err := h.Render("checks", protocol.SlotContext{Params: map[string]string{"check": "db1"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := seen.Load().(map[string]string); got["check"] != "db1" || len(got) != 1 {
		t.Errorf("params not forwarded: %v", got)
	}
	for _, bad := range []map[string]string{{"a": "1", "b": "2"}, {"check": ""}, {"Check": "x"}, {"check": "a\u202eb"}} {
		if _, err := h.Render("checks", protocol.SlotContext{Params: bad}); err == nil {
			t.Errorf("params %v accepted", bad)
		}
	}
}

func TestFakeAlertSectionParams(t *testing.T) {
	h := New(t, "probe", nil, nil)
	h.SetManifest(manifest.Manifest{ID: "probe", Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{
		{Slot: manifest.SlotAlertSection, ID: "sec"}, {Slot: manifest.SlotContainerSection, ID: "csec"}}}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	p.HandleSlot("sec", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) { return nil, nil })
	p.HandleSlot("csec", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) { return nil, nil })
	h.Start(p)
	if _, err := h.Render("sec", protocol.SlotContext{Params: map[string]string{"alert": "disk:/ data"}}); err != nil {
		t.Errorf("alert param refused: %v", err)
	}
	for _, bad := range []map[string]string{{"check": "x"}, {"alert": "k", "x": "y"}, {"alert": "a\u202eb"}} {
		if _, err := h.Render("sec", protocol.SlotContext{Params: bad}); err == nil {
			t.Errorf("alert section accepted %v", bad)
		}
	}
	if _, err := h.Render("csec", protocol.SlotContext{Params: map[string]string{"alert": "k"}}); err == nil {
		t.Error("container.section accepted a param")
	}
}
