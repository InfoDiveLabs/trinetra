package web

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func statTile(pid, sid, title string, s protocol.StatWidget) plugin.StatTile {
	return plugin.StatTile{PluginID: pid, PluginName: "Plugin " + pid, SlotID: sid, Title: title, Stat: s}
}

func optInStat(e *pluginEnv, keys ...string) {
	e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": keys})
}

var countStartRE = regexp.MustCompile(`<(?:a|div) class="count`)

// statRow returns the summary tiles, one string per tile, from the g-stat grid.
func statRow(body string) []string {
	i := strings.Index(body, `<div class="grid g-stat">`)
	j := strings.Index(body, `id="hbstrip"`)
	if i < 0 || j < i {
		return nil
	}
	grid := body[i:j]
	at := countStartRE.FindAllStringIndex(grid, -1)
	var out []string
	for k, m := range at {
		end := len(grid)
		if k+1 < len(at) {
			end = at[k+1][0]
		}
		out = append(out, grid[m[0]:end])
	}
	return out
}

func TestDashboardStatTiles(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{offer("uptime", manifest.SlotDashboardStat, "down", manifest.RoleViewer)}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		return []plugin.StatTile{statTile("uptime", "down", "Checks down", protocol.StatWidget{Value: "2", Tone: "crit", Href: "trinetra:page/checks"})}, nil
	}
	e := newPluginEnv(t, m)

	if body := e.get(RoleViewer, "/").Body.String(); strings.Contains(body, "Checks down") {
		t.Fatal("a tile the user has not opted into is shown")
	}
	optInStat(e, "stat:uptime/down")
	body := e.get(RoleViewer, "/").Body.String()
	row := statRow(body)
	if len(row) != 5 {
		t.Fatalf("stat row has %d tiles, want 4 core + 1", len(row))
	}
	tile := row[4]
	for _, want := range []string{`href="/p/uptime/checks"`, `count bad`, `<div class="n">2</div>`, `<div class="lb">Checks down</div>`} {
		if !strings.Contains(tile, want) {
			t.Errorf("tile missing %q: %s", want, tile)
		}
	}
}

func TestDashboardStatToneMapping(t *testing.T) {
	cases := []struct{ value, tone, want, not string }{
		{"1", "ok", "count good", ""},
		{"1", "warn", "count warnc", ""},
		{"1", "", "class=\"count\"", "good"},
		{"None", "ok", "class=\"count\"", "good"},
		{"1", "evil", "class=\"count\"", "evil"},
	}
	for _, c := range cases {
		m := newFakeManager()
		m.offers = []plugin.SlotOffer{offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
		m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
			return []plugin.StatTile{statTile("p", "s", "T", protocol.StatWidget{Value: c.value, Tone: c.tone})}, nil
		}
		e := newPluginEnv(t, m)
		optInStat(e, "stat:p/s")
		row := statRow(e.get(RoleViewer, "/").Body.String())
		if len(row) != 5 || !strings.Contains(row[4], c.want) || c.not != "" && strings.Contains(row[4], c.not) {
			t.Errorf("value %q tone %q: want %q without %q in %v", c.value, c.tone, c.want, c.not, row)
		}
	}
}

func TestDashboardStatEmptyAndUnsafeAbsent(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{
		offer("a", manifest.SlotDashboardStat, "s", manifest.RoleViewer),
		offer("b", manifest.SlotDashboardStat, "s", manifest.RoleViewer),
		offer("c", manifest.SlotDashboardStat, "s", manifest.RoleViewer),
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		return []plugin.StatTile{
			statTile("a", "s", "EmptyTile", protocol.StatWidget{}),
			statTile("b", "s", "BidiTile‮", protocol.StatWidget{Value: "1"}),
			statTile("c", "s", "Bad href", protocol.StatWidget{Value: "1", Href: "javascript:alert(1)"}),
		}, nil
	}
	e := newPluginEnv(t, m)
	optInStat(e, "stat:a/s", "stat:b/s", "stat:c/s")
	body := e.get(RoleViewer, "/").Body.String()
	row := statRow(body)
	if len(row) != 5 {
		t.Fatalf("stat row has %d tiles, want 4 core + the one with a bad link", len(row))
	}
	if strings.Contains(body, "EmptyTile") || strings.Contains(body, "BidiTile") || strings.Contains(body, "javascript:") {
		t.Error("an empty, bidi or unsafe-link tile reached the page")
	}
	if !strings.Contains(row[4], `<div class="count`) || strings.Contains(row[4], "<a ") {
		t.Errorf("a tile with a refused link must render unlinked: %s", row[4])
	}
}

func TestDashboardStatErrorOrSlowKeepsCore(t *testing.T) {
	for name, fn := range map[string]func(string, manifest.Role) ([]plugin.StatTile, error){
		"error": func(string, manifest.Role) ([]plugin.StatTile, error) { return nil, errors.New("down") },
		"slow": func(string, manifest.Role) ([]plugin.StatTile, error) {
			time.Sleep(3 * time.Second)
			return []plugin.StatTile{statTile("p", "s", "Late", protocol.StatWidget{Value: "1"})}, nil
		},
		"panic": func(string, manifest.Role) ([]plugin.StatTile, error) { panic("boom") },
	} {
		m := newFakeManager()
		m.offers = []plugin.SlotOffer{offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
		m.statsFn = fn
		e := newPluginEnv(t, m)
		optInStat(e, "stat:p/s")
		start := time.Now()
		rr := e.get(RoleViewer, "/")
		if rr.Code != http.StatusOK || len(statRow(rr.Body.String())) != 4 || strings.Contains(rr.Body.String(), "Late") {
			t.Errorf("%s: code %d, %d tiles", name, rr.Code, len(statRow(rr.Body.String())))
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: dashboard took %v", name, d)
		}
	}
}

func TestDashboardStatsOptInAndPanelsPage(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
	e := newPluginEnv(t, m)
	page := e.get(RoleViewer, "/dashboard/panels").Body.String()
	if !strings.Contains(page, `value="stat:p/s"`) {
		t.Errorf("panels page does not list the stat tile: %s", page)
	}
	if body := e.get(RoleViewer, "/").Body.String(); !strings.Contains(body, "choose panels") {
		t.Error("dashboard has no way to choose a stat tile")
	}
	e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"stat:p/s", "stat:evil/x"}})
	if page := e.get(RoleViewer, "/dashboard/panels").Body.String(); !strings.Contains(page, `value="stat:p/s" checked`) || strings.Contains(page, "evil") {
		t.Errorf("opt-in not saved or unknown key kept: %s", page)
	}
}

func TestDashboardStatCSSWrapsLongHosts(t *testing.T) {
	b, _ := assetsFS.ReadFile("assets/style.css")
	css := string(b)
	for _, want := range []string{".count .lb{", "overflow-wrap:anywhere"} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	i := strings.Index(css, ".count .host{")
	if i < 0 || !strings.Contains(css[i:i+strings.Index(css[i:], "}")], "overflow-wrap:anywhere") {
		t.Error(".count .host must wrap long hosts")
	}
}

func TestDashboardStatExternalHostAndCap(t *testing.T) {
	m := newFakeManager()
	var tiles []plugin.StatTile
	var keys []string
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		m.offers = append(m.offers, offer(id, manifest.SlotDashboardStat, "s", manifest.RoleViewer))
		s := protocol.StatWidget{Value: "1"}
		if id == "a" {
			s.Href = "https://very-long-subdomain.example-monitoring-provider.com/status"
		}
		tiles = append(tiles, statTile(id, "s", "T"+id, s))
		keys = append(keys, "stat:"+id+"/s")
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) { return tiles, nil }
	e := newPluginEnv(t, m)
	optInStat(e, keys[:4]...)
	row := statRow(e.get(RoleViewer, "/").Body.String())
	if len(row) != 8 {
		t.Fatalf("stat row has %d tiles, want 4 core + 4", len(row))
	}
	for _, want := range []string{`target="_blank"`, `rel="noopener noreferrer nofollow"`, `<div class="lb host mono">very-long-subdomain.example-monitoring-provider.com</div>`} {
		if !strings.Contains(row[4], want) {
			t.Errorf("external tile missing %q: %s", want, row[4])
		}
	}
}

func TestDashboardStatOptInBeforeCap(t *testing.T) {
	m := newFakeManager()
	var tiles []plugin.StatTile
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		m.offers = append(m.offers, offer(id, manifest.SlotDashboardStat, "s", manifest.RoleViewer))
		tiles = append(tiles, statTile(id, "s", "T"+id, protocol.StatWidget{Value: "1"}))
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) { return tiles, nil }
	e := newPluginEnv(t, m)
	optInStat(e, "stat:e/s", "stat:f/s")
	row := statRow(e.get(RoleViewer, "/").Body.String())
	if len(row) != 6 || !strings.Contains(row[4], "Te") || !strings.Contains(row[5], "Tf") {
		t.Fatalf("opted-in 5th and 6th tiles missing: %d tiles %v", len(row), row)
	}
	if rr := e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"stat:a/s", "stat:b/s", "stat:c/s", "stat:d/s", "stat:e/s"}}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("saving 5 stat tiles: status %d, want 422", rr.Code)
	}
}

func TestDashboardStatWordValueIsSmall(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{offer("p", manifest.SlotDashboardStat, "s", manifest.RoleViewer), offer("q", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		return []plugin.StatTile{statTile("p", "s", "W", protocol.StatWidget{Value: "None", Tone: "ok"}), statTile("q", "s", "N", protocol.StatWidget{Value: "12"})}, nil
	}
	e := newPluginEnv(t, m)
	optInStat(e, "stat:p/s", "stat:q/s")
	row := statRow(e.get(RoleViewer, "/").Body.String())
	if len(row) != 6 || !strings.Contains(row[4], `<div class="n word">None</div>`) || strings.Contains(row[4], "good") {
		t.Errorf("word value: %s", row[4])
	}
	if strings.Contains(row[5], "word") {
		t.Errorf("number value got the word style: %s", row[5])
	}
	b, _ := assetsFS.ReadFile("assets/style.css")
	if !strings.Contains(string(b), ".count .n.word{") {
		t.Error("style.css has no .count .n.word rule")
	}
}

func TestDashboardStatLogsRealErrorsButNotAnOldChild(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		warn bool
	}{{"old child", fmt.Errorf("node n1: %w", protocol.ErrUnavailable), false}, {"real error", errors.New("kaboom-real"), true}} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(prev)
			m := newFakeManager()
			m.offers = []plugin.SlotOffer{offer("a", manifest.SlotDashboardStat, "s", manifest.RoleViewer)}
			m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) { return nil, c.err }
			e := newPluginEnv(t, m)
			optInStat(e, "stat:a/s")
			e.get(RoleViewer, "/")
			if got := strings.Contains(buf.String(), "plugin stat tiles"); got != c.warn {
				t.Fatalf("warned=%v want %v: %s", got, c.warn, buf.String())
			}
		})
	}
}
