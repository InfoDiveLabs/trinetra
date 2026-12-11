package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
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
		".plugin-widget:not(.pw-group):has(.plugin-table-wrap>table.cards){background:transparent; border:0; padding:0}",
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

const (
	longContainerName = "registry-mirror-proxy-cache-eu-west-1-prod-blue-green-canary"
	hexContainerName  = "4f1c2a9be7d36580aa1fe9c0b3d2e7f1c4a8b6d09e3f2a1b7c5d8e6f0a9b3c2d1"
)

func TestPickerRendersLongNamesInsideWrappingLabels(t *testing.T) {
	tm := &targetsManager{fakeManager: newFakeManager(enabledDockerStatus())}
	e := newPluginEnv(t, nil)
	v := monitoringTestView()
	v.Containers = []MonitoringContainerView{{Name: longContainerName, State: "running"}, {Name: hexContainerName, State: "exited"}}
	e.d.API = fakeAPI{monitoring: v}
	e.d.Plugins = func() plugin.Manager { return tm }
	e.h = newHandler(e.d)
	body := e.get(RoleAdmin, "/integrations/demo").Body.String()
	for _, n := range []string{longContainerName, hexContainerName} {
		if !strings.Contains(body, `<label class="chk"><input type="checkbox" name="targets.docker.control" value="`+n+`"`) {
			t.Errorf("long name %s is not a picker label", n)
		}
	}
	css := styleCSS(t)
	if !strings.Contains(css, ".target-picker label{overflow-wrap:anywhere}") || !strings.Contains(css, ".target-picker label.chk{min-width:0}") {
		t.Error("picker labels cannot shrink below a long unbroken name")
	}
}
