package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	statTileWait   = 300 * time.Millisecond
	maxStatTiles   = 4
	maxStatValue   = 12
	maxStatSubtext = 64
)

// statTileView is one plugin tile in the dashboard's stat row.
type statTileView struct {
	Value, Unit, Label, Hint string
	Class                    string
	Word                     bool
	Href, Host               string
	External                 bool
}

func statKey(pluginID, slotID string) string { return "stat:" + pluginID + "/" + slotID }

func statOffers(r *http.Request, d Deps) []plugin.SlotOffer {
	return slotOffers(r, d, manifest.SlotDashboardStat)
}

// dashboardStatTiles returns the opted-in plugin tiles; it waits at most statTileWait, and a failure or a slow plugin yields no tiles.
func dashboardStatTiles(r *http.Request, d Deps) []statTileView {
	m := pluginManager(d)
	if m == nil {
		return nil
	}
	chosen := newPanelStore(d.StateDir).Get(auditUser(r))
	if !slices.ContainsFunc(chosen, func(k string) bool { return strings.HasPrefix(k, "stat:") }) {
		return nil
	}
	node, role := pluginNodeID(r), manifest.Role(currentRole(r))
	type result struct {
		tiles []plugin.StatTile
		err   error
	}
	ch := make(chan result, 1)
	safego.Once("web", func(context.Context) {
		out := result{err: errRenderPanicked}
		defer func() { ch <- out }()
		out.tiles, out.err = m.StatTiles(node, role)
	})
	var res result
	select {
	case res = <-ch:
	case <-time.After(statTileWait):
		webLog.Warnf("web: plugin stat tiles: no answer in %v", statTileWait)
		return nil
	}
	if res.err != nil {
		if !errors.Is(res.err, protocol.ErrUnavailable) {
			webLog.Warnf("web: plugin stat tiles: %v", res.err)
		}
		return nil
	}
	offered := map[string]bool{}
	for _, o := range statOffers(r, d) {
		offered[statKey(o.PluginID, o.SlotID)] = true
	}
	prefix := nodeFrom(r).Prefix
	var out []statTileView
	for _, t := range res.tiles {
		k := statKey(t.PluginID, t.SlotID)
		if !offered[k] || !slices.Contains(chosen, k) {
			continue
		}
		if v, ok := newStatTileView(t, prefix); ok {
			out = append(out, v)
		}
		if len(out) == maxStatTiles {
			break
		}
	}
	return out
}

func plainStatText(s string, limit int) bool {
	return utf8.RuneCountInString(s) <= limit && !plugin.HasBidiOrC1(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// newStatTileView maps a tile to its view; a tile with no value or unsafe text is not shown, and one whose link is refused is shown unlinked.
func newStatTileView(t plugin.StatTile, nodePrefix string) (statTileView, bool) {
	s := t.Stat
	if s.Value == "" || !plainStatText(s.Value, maxStatValue) || !plainStatText(s.Unit, maxStatSubtext) || !plainStatText(s.Hint, maxStatSubtext) ||
		t.Title == "" || !plainStatText(t.Title, maxActionText) {
		return statTileView{}, false
	}
	v := statTileView{Value: s.Value, Unit: s.Unit, Label: t.Title, Hint: s.Hint}
	v.Word = !leadingDigit(s.Value)
	switch statTone(&s) {
	case "ok":
		v.Class = "good"
	case "warn":
		v.Class = "warnc"
	case "crit":
		v.Class = "bad"
	}
	if s.Href != "" {
		m := manifest.Manifest{ID: t.PluginID}
		if ref, err := protocol.ParseRef(s.Href); err == nil && ref.Kind == protocol.RefPage {
			m.Contributes.Slots = []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: ref.ID}}
		}
		if ref, err := resolveRef(s.Href, plugin.Status{ID: t.PluginID, Manifest: m}, nodePrefix); err == nil {
			v.Href, v.Host, v.External = ref.Href, ref.Host, ref.External
		}
	}
	return v, true
}
