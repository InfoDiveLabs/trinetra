package web

import (
	"strings"
	"testing"
)

func styleCSS(t *testing.T) string {
	t.Helper()
	b, err := assetsFS.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPluginHostSectionHasCardSpacing(t *testing.T) {
	if !strings.Contains(styleCSS(t), ".plugin-section{margin-top:14px}") {
		t.Error("plugin host sections need the grid gap as top margin")
	}
}

func TestDashboardPluginPanelPacksStatsAndSpansWhenBusy(t *testing.T) {
	css := styleCSS(t)
	for _, want := range []string{
		".plugin-panels .plugin-slot{grid-template-columns:repeat(2,minmax(0,1fr))}",
		".plugin-panels .plugin-slot>.pw-stat{grid-column:auto}",
		".plugin-panels>.plugin-panel:has(.plugin-slot>.plugin-widget:nth-child(3)){grid-column:1/-1}",
		".pw-timeseries{grid-column:span 2}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}
