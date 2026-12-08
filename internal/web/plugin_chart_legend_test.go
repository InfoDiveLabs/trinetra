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
