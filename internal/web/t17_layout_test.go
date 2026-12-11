package web

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const emptyCellHTML = `<span class="note mono">-</span>`

var bareEmptyCellRE = regexp.MustCompile(`<td[^\n]*(?:\{\{else\}\}(?:--|-|—)\{\{end\}\}|\{\{orDash)`)

func TestEmptyCellOneGlyph(t *testing.T) {
	ents, err := fs.ReadDir(templatesFS, "templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range ents {
		b, err := fs.ReadFile(templatesFS, "templates/"+ent.Name())
		if err != nil {
			t.Fatal(err)
		}
		for i, ln := range strings.Split(string(b), "\n") {
			if bareEmptyCellRE.MatchString(ln) {
				t.Errorf("%s:%d: table cell falls back to a bare glyph, want %s", ent.Name(), i+1, emptyCellHTML)
			}
		}
	}
	b, _ := fs.ReadFile(templatesFS, "templates/plugin_widgets.html")
	if !strings.Contains(string(b), `{{if .Empty}}`+emptyCellHTML) {
		t.Error("plugin empty cell differs from the core empty cell")
	}
}

func TestDisabledButtonsDoNotChangeOnHover(t *testing.T) {
	css := styleCSS(t)
	for _, want := range []string{
		".btn.primary:disabled:hover{border-color:var(--signal)}",
		".btn.danger:disabled:hover{border-color:color-mix(in oklab,var(--crit) 40%,var(--border))}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}

func TestCardRowKeepsInlineValuesTogether(t *testing.T) {
	css := styleCSS(t)
	if !strings.Contains(css, "table.cards td .cell-group{") {
		t.Error("style.css has no .cell-group rule for card mode")
	}
	for _, f := range []string{"errors.html", "fleet.html"} {
		b, _ := fs.ReadFile(templatesFS, "templates/"+f)
		if !strings.Contains(string(b), `class="cell-group"`) {
			t.Errorf("%s: multi-value cell is not wrapped in .cell-group", f)
		}
	}
}

func TestStatValueSpacingIsConsistent(t *testing.T) {
	b, _ := fs.ReadFile(templatesFS, "templates/dashboard.html")
	if strings.Contains(string(b), `<span class="of">/ `) {
		t.Error(`dashboard stat denominator has a space after "/"`)
	}
}

func TestLeadingDigit(t *testing.T) {
	for s, want := range map[string]bool{"3": true, "3/5": true, "0.4": true, "": false, "None": false, "-2": false, " 3": false, "x1": false} {
		if got := leadingDigit(s); got != want {
			t.Errorf("leadingDigit(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestDashboardTileLimitShowsInlineMessage(t *testing.T) {
	m := newFakeManager()
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		m.offers = append(m.offers, offer(id, manifest.SlotDashboardStat, "s", manifest.RoleViewer))
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		var out []plugin.StatTile
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			out = append(out, statTile(id, "s", "T"+id, protocol.StatWidget{Value: "1"}))
		}
		return out, nil
	}
	e := newPluginEnv(t, m)
	rr := e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"stat:a/s", "stat:b/s", "stat:c/s", "stat:d/s", "stat:e/s"}})
	if rr.Code != http.StatusUnprocessableEntity && rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Pick at most 4 tiles") || !strings.Contains(body, `class="field-err"`) {
		t.Errorf("no inline message in the form page: %s", body)
	}
	if !strings.Contains(body, `<form method="post" action="/dashboard/panels">`) {
		t.Error("not the dashboard panels form")
	}
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		if !strings.Contains(body, `value="stat:`+k+`/s" checked`) {
			t.Errorf("selection for %s not kept", k)
		}
	}
	if page := e.get(RoleViewer, "/dashboard/panels").Body.String(); strings.Contains(page, "checked") {
		t.Error("a refused save must not store anything")
	}
}
