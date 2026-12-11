package web

import (
	"regexp"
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

func TestPluginCSSRules(t *testing.T) {
	css := styleCSS(t)
	for _, want := range []string{
		".pw-plain{white-space:pre-wrap; overflow-wrap:anywhere}",
		".pw-text{overflow-wrap:anywhere}",
		".pw-code{margin:0; white-space:pre-wrap; overflow-wrap:anywhere",
		".plugin-slot .pw-host-mark,.plugin-slot .pw-run{display:none}",
		"dl.pw-kv{display:grid;",
		"dl.pw-kv dd{margin:0; font-family:var(--font-mono); text-align:right; overflow-wrap:anywhere}",
		".plugin-widget:has(.plugin-table-wrap>table.cards){background:transparent; border:0; padding:0}",
		".pw-copy{position:static; justify-self:end}",
		"table.cards td.pw-low{display:none}",
		".pw-scroll-hint{",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	if regexp.MustCompile(`(^|[\s,}])\.pw-kv[\s{,]`).MatchString(css) {
		t.Error("a .pw-kv rule is not scoped to dl.pw-kv, so it also styles the widget and group-member wrappers")
	}
	if regexp.MustCompile(`\.pw-more summary\{[^}]*display:flex`).MatchString(css) {
		t.Error("the More summary lost its disclosure marker")
	}
	if strings.Contains(css, "padding:10px 76px 10px 12px") {
		t.Error("code text keeps a full-height Copy gutter")
	}
	if strings.Contains(css, ".pw-text .pw-host-mark") {
		t.Error("host-mark hiding is still scoped to .pw-text")
	}
	if regexp.MustCompile(`pw-row-actions[^{}]*\{[^}]*min-width`).MatchString(css) {
		t.Error("a rule gives td.pw-row-actions a min-width")
	}
	kv := regexp.MustCompile(`\.kv dd\{([^}]*)\}`).FindStringSubmatch(css)
	if kv == nil || !strings.Contains(kv[1], "font-family:var(--font-mono)") || !strings.Contains(kv[1], "text-align:right") {
		t.Errorf("core .kv dd changed: %v", kv)
	}
}

func TestPickerWraps(t *testing.T) {
	css := styleCSS(t)
	for _, want := range []string{".target-picker{min-width:0;", ".target-picker label{overflow-wrap:anywhere}", "textarea.cfg-lines{"} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}
