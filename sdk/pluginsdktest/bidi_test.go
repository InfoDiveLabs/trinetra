package pluginsdktest

import (
	"context"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFakeHostRefusesBidiAndC1(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var bad string
	cell := func(s string) protocol.Cell { return protocol.Cell{Text: s} }
	widgets := map[string]func() protocol.Widget{
		"title": func() protocol.Widget { return pluginsdk.Text("a"+bad+"b", "x") },
		"column": func() protocol.Widget {
			return pluginsdk.TypedTable("t", []protocol.Column{{Label: "a" + bad}}, [][]protocol.Cell{{cell("x")}})
		},
		"cell": func() protocol.Widget {
			return pluginsdk.TypedTable("t", []protocol.Column{{Label: "a"}}, [][]protocol.Cell{{cell("a" + bad)}})
		},
		"kv key": func() protocol.Widget { return pluginsdk.KV("t", protocol.KV{Key: "a" + bad, Value: "v"}) },
		"status": func() protocol.Widget {
			return pluginsdk.Status("t", protocol.StatusItem{Name: "a" + bad, State: "up"})
		},
		"form field": func() protocol.Widget {
			return pluginsdk.Form("t", "go", "Go", protocol.FormField{Name: "n", Label: "a" + bad, Type: "string"})
		},
		"form submit": func() protocol.Widget {
			return pluginsdk.Form("t", "go", "a"+bad, protocol.FormField{Name: "n", Label: "x", Type: "string"})
		},
		"legacy column": func() protocol.Widget { return pluginsdk.Table("t", []string{"a" + bad}, [][]string{{"x"}}) },
		"link text": func() protocol.Widget {
			return pluginsdk.Link("t", "a"+bad, protocol.Link{Label: "ok", URL: "trinetra:page/main"})
		},
		"link label": func() protocol.Widget {
			return pluginsdk.Link("t", "x", protocol.Link{Label: "a" + bad, URL: "trinetra:page/main"})
		},
	}
	for name, w := range widgets {
		p.HandleSlot(name, func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
			return []protocol.Widget{w()}, nil
		})
	}
	p.HandleRows("c", func(context.Context, pluginsdk.RowsRequest) (map[string]protocol.Cell, error) {
		return map[string]protocol.Cell{"a": cell("x" + bad)}, nil
	})
	h.Start(p)
	for _, c := range []rune{0x061c, 0x85, 0x9f, 0x200e, 0x200f, 0x202a, 0x202e, 0x2066, 0x2069} {
		bad = string(c)
		for name := range widgets {
			if _, err := h.Render(name, protocol.SlotContext{}); err == nil {
				t.Errorf("%U in %s: accepted", c, name)
			}
		}
		if _, err := h.RenderRows("c", []protocol.RowRef{{Key: "a"}}, manifest.RoleViewer); err == nil {
			t.Errorf("%U in a row cell: accepted", c)
		}
	}
	bad = "é"
	for name := range widgets {
		if _, err := h.Render(name, protocol.SlotContext{}); err != nil {
			t.Errorf("clean %s refused: %v", name, err)
		}
	}
	if _, err := h.RenderRows("c", []protocol.RowRef{{Key: "a"}}, manifest.RoleViewer); err != nil {
		t.Errorf("clean row cell refused: %v", err)
	}
}
