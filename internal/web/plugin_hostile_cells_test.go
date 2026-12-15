package web

import (
	"math"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestOneBadMeterKeepsTheView(t *testing.T) {
	over, under, nan, inf, ok := 1.7, -0.4, math.NaN(), math.Inf(1), 0.5
	tbl := typedW(cols("Name", "Use"),
		[]protocol.Cell{txt("alpha"), {Meter: &over}},
		[]protocol.Cell{txt("beta"), {Meter: &under}},
		[]protocol.Cell{txt("gamma"), {Meter: &nan, Text: "nan"}},
		[]protocol.Cell{txt("delta"), {Meter: &inf}},
		[]protocol.Cell{txt("epsilon"), {Meter: &ok}},
	)
	if _, err := validateView(protocol.RenderResult{Widgets: []protocol.Widget{tbl, statW("7")}}, testStatus()); err != nil {
		t.Fatalf("one bad meter refused the view: %v", err)
	}
	m := newFakeManager(demoStatus())
	m.offers = []plugin.SlotOffer{offer("demo", manifest.SlotNavPage, "main", manifest.RoleViewer)}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{tbl, statW("7")}}, nil
	}
	code, body := fragment(t, newPluginEnv(t, m), RoleViewer, "/plugins/slot?slot=nav.page&plugin=demo&slot_id=main")
	for _, want := range []string{"alpha", "beta", "gamma", "delta", "epsilon", "width:100%", "width:0%", "width:50%"} {
		if code != 200 || !strings.Contains(body, want) {
			t.Fatalf("%d, missing %q:\n%s", code, want, body)
		}
	}
	for _, bad := range []string{"width:170%", "width:-40%", "NaN", "Inf"} {
		if strings.Contains(body, bad) {
			t.Errorf("%q reached the page", bad)
		}
	}
}
