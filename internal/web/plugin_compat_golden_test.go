package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Goldens under testdata/compat/beta2 are the output of beta.2 (2ed092dd) for views captured from the shipped
// containers 0.1.0 (host_api ^1.3) and issues 0.1.0 (host_api ^1.4) plugins; regenerate only on a beta.2 checkout
// with UPDATE_GOLDEN=1. The current output must equal them after the named normalisations below.

type compatNorm struct {
	name string // the ruling that intended the change
	re   *regexp.Regexp
	to   string
}

var compatNorms = []compatNorm{
	{"Task 8 / 12b: slots carry data-src for refresh", regexp.MustCompile(` data-src="[^"]*"`), ""},
	{"Task 8: slot loader carries data-plugin-name", regexp.MustCompile(` data-plugin-name="[^"]*"`), ""},
	{"Task 13/17: card mode on phones, table class", regexp.MustCompile(`<table class="cards">`), "<table>"},
	{"Task 13/17: card mode on phones, data-label on cells", regexp.MustCompile(` data-label="[^"]*"`), ""},
	{"spec 8.2: one host dialog in base.html, a body child on full pages", regexp.MustCompile(`(?s)\n?<dialog id="plugin-confirm".*?</dialog>`), ""},
	{"ruling 35 / spec 8.2: inline run form becomes a confirm link, normalised to one token", regexp.MustCompile(`(?s)<form method="post" action="/plugins/action" class="pw-action[^"]*">.*?</form>|<a class="btn ghost pw-open"[^>]*>[^<]*</a>`), "[ACTION]"},
	{"spec 4 title suppression: a widget title equal to the slot title is dropped", regexp.MustCompile(`<div class="head"><span class="eyebrow">(?:Containers|Issue drafts)</span></div>`), ""},
	{"Task 7: an empty slot renders no wrapper; an empty page shows the host empty state", regexp.MustCompile(`(?s)<div class="plugin-slot" data-plugin="[a-z]+">\s*</div>|<div class="plugin-slot plugin-empty">.*?Nothing to show yet\.</div></div></div>`), "[EMPTY]"},
	{"asset cache-busting hash changes with the assets", regexp.MustCompile(`\?v=[0-9a-f]+`), ""},
	{"meta csrf token is per session", regexp.MustCompile(`(name="csrf-token" content=")[^"]*`), "${1}X"},
	{"per-response CSP nonce", regexp.MustCompile(`(nonce=")[^"]*`), "${1}X"},
	{"user count in the sidebar depends on how many test sessions were seeded", regexp.MustCompile(`<span class="ct">\d+</span>`), ""},
	{"CSRF token is per session", regexp.MustCompile(`(name="csrf_token" value=")[^"]*`), "${1}X"},
}

func compatNormalise(s string) string {
	for _, n := range compatNorms {
		s = n.re.ReplaceAllString(s, n.to)
	}
	if strings.TrimSpace(s) == "" {
		return "[EMPTY]"
	}
	return s
}

func fixtureWidgets(t *testing.T, name string) []protocol.Widget {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "compat", "fixtures", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var ws []protocol.Widget
	if err := json.Unmarshal(b, &ws); err != nil {
		t.Fatal(err)
	}
	return ws
}

type compatCase struct {
	id, api string
	slots   []manifest.SlotDecl
	views   map[string]string
	surface map[string]string
}

func TestOldPluginGoldens(t *testing.T) {
	cases := []compatCase{
		{"containers", "^1.3", []manifest.SlotDecl{
			{Slot: manifest.SlotNavPage, ID: "containers", Title: "Containers", MinRole: manifest.RoleViewer},
			{Slot: manifest.SlotContainerAction, ID: "stop", Title: "Stop", MinRole: manifest.RoleAdmin},
		}, map[string]string{"containers": "containers-0.1.0-page", "stop": "containers-0.1.0-drawer-stop"}, map[string]string{
			"page-fragment":   "/plugins/slot?slot=nav.page&plugin=containers&slot_id=containers",
			"page-full":       "/p/containers/containers",
			"drawer-fragment": "/plugins/slot?slot=container.action&plugin=containers&slot_id=stop&container=web",
		}},
		{"containers", "^1.3", []manifest.SlotDecl{
			{Slot: manifest.SlotNavPage, ID: "containers", Title: "Containers", MinRole: manifest.RoleViewer},
			{Slot: manifest.SlotContainerAction, ID: "stop", Title: "Stop", MinRole: manifest.RoleAdmin},
		}, map[string]string{"containers": "containers-0.1.0-page-empty", "stop": "containers-0.1.0-drawer-none"}, map[string]string{
			"untargeted-page": "/plugins/slot?slot=nav.page&plugin=containers&slot_id=containers",
			"empty-drawer":    "/plugins/slot?slot=container.action&plugin=containers&slot_id=stop&container=db",
		}},
		{"issues", "^1.4", []manifest.SlotDecl{
			{Slot: manifest.SlotNavPage, ID: "issues", Title: "Issue drafts", MinRole: manifest.RoleAdmin},
		}, map[string]string{"issues": "issues-0.1.0-page"}, map[string]string{
			"page-fragment": "/plugins/slot?slot=nav.page&plugin=issues&slot_id=issues",
			"page-full":     "/p/issues/issues",
		}},
		{"issues", "^1.4", []manifest.SlotDecl{
			{Slot: manifest.SlotNavPage, ID: "issues", Title: "Issue drafts", MinRole: manifest.RoleAdmin},
		}, map[string]string{"issues": "issues-0.1.0-page-empty"}, map[string]string{
			"empty-page": "/plugins/slot?slot=nav.page&plugin=issues&slot_id=issues",
		}},
	}
	for _, c := range cases {
		st := demoStatus()
		st.ID, st.Manifest.ID, st.Manifest.Name, st.Manifest.HostAPI = c.id, c.id, c.id, c.api
		st.Manifest.Contributes.Slots = c.slots
		st.Manifest.Contributes.Actions = []manifest.ActionDecl{
			{ID: "stop", Label: "Stop", MinRole: manifest.RoleAdmin, Mutating: true},
			{ID: "restart", Label: "Restart", MinRole: manifest.RoleAdmin, Mutating: true},
			{ID: "start", Label: "Start", MinRole: manifest.RoleAdmin, Mutating: true},
		}
		m := newFakeManager(st)
		for _, d := range c.slots {
			m.offers = append(m.offers, plugin.SlotOffer{PluginID: c.id, PluginName: c.id, Slot: d.Slot, SlotID: d.ID, Title: d.Title, MinRole: d.MinRole})
		}
		m.renderFn = func(r plugin.UIRequest) (protocol.RenderResult, error) {
			return protocol.RenderResult{Widgets: fixtureWidgets(t, c.views[r.Request.SlotID])}, nil
		}
		e := newPluginEnv(t, m)
		for name, target := range c.surface {
			rr := e.get(RoleAdmin, target)
			if rr.Code != 200 {
				t.Fatalf("%s %s: %d", c.id, name, rr.Code)
			}
			path := filepath.Join("testdata", "compat", "beta2", c.id+"-"+name+".html")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, rr.Body.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, w := compatNormalise(rr.Body.String()), compatNormalise(string(want)); got != w {
				t.Errorf("%s %s differs from beta.2 (%s) beyond the named changes:\n--- got\n%s\n--- want\n%s", c.id, name, path, got, w)
			}
		}
	}
}
