package web

import (
	"strings"
	"testing"
)

func TestPluginChartLegendHidesValuesUntilHover(t *testing.T) {
	if !strings.Contains(styleCSS(t), ".plugin-chart:not(.hov) .u-legend .u-value") {
		t.Error("plugin chart legends show '--' placeholders when idle")
	}
	b, err := assetsFS.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "classList.add('hov')") {
		t.Error("app.js does not toggle .hov on plugin charts")
	}
}

func TestChartPinsWindow(t *testing.T) {
	b, err := assetsFS.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	i := strings.Index(js, "function swBootPluginCharts")
	if i < 0 {
		t.Fatal("no swBootPluginCharts")
	}
	fn := js[i:]
	for _, want := range []string{"scales:", "Math.max(from,first-300):from,to]", "dataset.unit==='%'", "range:[0,100]", "hasPoint"} {
		if !strings.Contains(fn, want) {
			t.Errorf("swBootPluginCharts missing %q", want)
		}
	}
}

func TestChartClampsToTheDataAndSaysWhenThereIsNone(t *testing.T) {
	b, _ := assetsFS.ReadFile("assets/app.js")
	fn := string(b)[strings.Index(string(b), "function swBootPluginCharts"):]
	for _, want := range []string{"No data yet. The first points appear within a minute", "isFinite(first)"} {
		if !strings.Contains(fn, want) {
			t.Errorf("swBootPluginCharts missing %q", want)
		}
	}
}

func TestChartLegendIsNotTheTableHeaderStyle(t *testing.T) {
	css := styleCSS(t)
	i := strings.Index(css, ".plugin-chart .u-legend th{")
	if i < 0 {
		t.Fatal("no legend th rule")
	}
	rule := css[i : i+strings.Index(css[i:], "}")]
	for _, want := range []string{"text-transform:none", "position:static", "letter-spacing:0"} {
		if !strings.Contains(rule, want) {
			t.Errorf("legend th rule lacks %q: %s", want, rule)
		}
	}
}
