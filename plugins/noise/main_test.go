package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermAlertsRead}

func TestManifestValid(t *testing.T) {
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.Check(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "noise" || len(m.Permissions) != 1 || m.Permissions[0] != manifest.PermAlertsRead {
		t.Fatalf("manifest = %s %v", m.ID, m.Permissions)
	}
	if m.HostAPI != "^1.1" {
		t.Errorf("host_api = %q", m.HostAPI)
	}
	if _, ok := m.SlotDecl(manifest.SlotNavPage, "noise"); !ok {
		t.Error("nav.page/noise missing")
	}
}

func newEnv(t *testing.T, granted []manifest.Permission) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	a := newApp()
	a.loc = time.UTC
	a.now = func() time.Time { return time.Unix(t0+6*86400, 0) }
	h := pluginsdktest.New(t, "noise", granted, map[string]any{})
	h.Start(a.p)
	return h, a
}

func newestFirst(recs []pluginsdk.AlertRecord) []pluginsdk.AlertRecord {
	out := make([]pluginsdk.AlertRecord, len(recs))
	for i, r := range recs {
		out[len(recs)-1-i] = r
	}
	return out
}

func TestAgainstFakeHost(t *testing.T) {
	h, a := newEnv(t, perms)
	var recs []pluginsdk.AlertRecord
	for i := 0; i < 5; i++ {
		at := t0 + 3*86400 + int64(i)*600
		f := ev("mem", "fire", at)
		f.Title = "mem = 92.0 ≥ threshold 90.0"
		recs = append(recs, f, ev("mem", "recover", at+60))
	}
	recs = append(recs, ev("disk:/", "fire", t0+4*86400), pluginsdk.AlertRecord{Key: "digest", Kind: "report", Time: t0 + 4*86400})
	h.SetAlertHistory(newestFirst(recs))
	a.recompute()

	if st := h.Status(); st.State != "ok" || !strings.Contains(st.Message, "2 alerts") {
		t.Fatalf("status = %+v", st)
	}
	res, err := h.Render("noise", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Widgets) != 2 || res.Widgets[0].Kind != protocol.WidgetTable || res.Widgets[1].Kind != protocol.WidgetText {
		t.Fatalf("widgets = %+v", res.Widgets)
	}
	rows := res.Widgets[0].Table.Rows
	if len(rows) != 2 || rows[0][0] != "mem" || rows[0][1] != "5" || rows[0][2] != "yes" || rows[0][3] != "1m 0s" || rows[0][4] != "100%" {
		t.Fatalf("rows = %v", rows)
	}
	if !strings.Contains(rows[0][6], "Raise the threshold from 90 to about 92 (set thresholds.mem_pct)") {
		t.Errorf("suggestions = %q", rows[0][6])
	}
	if rows[1][0] != "disk:/" || rows[1][5] != "still firing" || rows[1][3] != "-" {
		t.Errorf("open row = %v", rows[1])
	}
}

func TestFakeHostPagesPastTheThousandCap(t *testing.T) {
	h, a := newEnv(t, perms)
	var recs []pluginsdk.AlertRecord
	for i := 0; i < 1500; i++ {
		recs = append(recs, ev(fmt.Sprintf("k%d", i%3), "fire", t0+86400+int64(i)*20))
	}
	h.SetAlertHistory(newestFirst(recs))
	a.recompute()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.res.events != 1500 || a.res.truncated {
		t.Fatalf("events=%d truncated=%v", a.res.events, a.res.truncated)
	}
}

func TestEmptyHistoryShowsEmptyState(t *testing.T) {
	h, a := newEnv(t, perms)
	a.recompute()
	res, err := h.Render("noise", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText || res.Widgets[0].Text.Text != emptyHint {
		t.Fatalf("widgets = %+v err=%v", res.Widgets, err)
	}
	if st := h.Status(); st.State != "ok" {
		t.Errorf("status = %+v", st)
	}
}

func TestBeforeFirstRunExplainsItself(t *testing.T) {
	h, _ := newEnv(t, perms)
	res, err := h.Render("noise", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 1 || !strings.Contains(res.Widgets[0].Text.Text, "Reading the alert history") {
		t.Fatalf("widgets = %+v err=%v", res.Widgets, err)
	}
}

func TestHistoryErrorReportsDegradedAndKeepsOldResults(t *testing.T) {
	h, a := newEnv(t, nil)
	a.recompute()
	if st := h.Status(); st.State != "degraded" || !strings.Contains(st.Message, "could not read alert history") {
		t.Fatalf("status = %+v", st)
	}
	res, err := h.Render("noise", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText || !strings.Contains(res.Widgets[0].Text.Text, "could not read") {
		t.Fatalf("widgets = %+v err=%v", res.Widgets, err)
	}

	a.mu.Lock()
	a.res = result{loaded: true, at: time.Unix(t0, 0), stats: []Stat{{Key: "k", Fires: 2}}}
	a.mu.Unlock()
	a.recompute()
	res, err = h.Render("noise", protocol.SlotContext{})
	if err != nil || len(res.Widgets) < 2 || res.Widgets[1].Kind != protocol.WidgetTable || res.Widgets[1].Table.Rows[0][0] != "k" {
		t.Fatalf("old results dropped on error: %+v err=%v", res.Widgets, err)
	}
}

func TestTruncatedNoteOnPage(t *testing.T) {
	res := result{loaded: true, truncated: true, oldest: t0, events: 20000, at: time.Unix(t0, 0), stats: []Stat{{Key: "k", Fires: 1}}}
	page := NoisePage(res, "", time.UTC)
	if page[0].Kind != protocol.WidgetText || !strings.Contains(page[0].Text.Text, "cut off at 20000 events") || !strings.Contains(page[0].Text.Text, "2026-12-01") {
		t.Fatalf("page = %+v", page[0])
	}
}

func TestPageCapsRows(t *testing.T) {
	var st []Stat
	for i := 0; i < maxRows+5; i++ {
		st = append(st, Stat{Key: fmt.Sprintf("k%03d", i), Fires: 1})
	}
	page := NoisePage(result{loaded: true, stats: st, at: time.Unix(t0, 0)}, "", time.UTC)
	if len(page[0].Table.Rows) != maxRows || !strings.Contains(page[1].Text.Text, "5 more alerts") {
		t.Fatalf("rows=%d page1=%+v", len(page[0].Table.Rows), page[1])
	}
}

func TestDurationText(t *testing.T) {
	for in, want := range map[int64]string{5: "5s", 90: "1m 30s", 3700: "1h 1m", 200000: "2d 7h"} {
		if got := duration(in); got != want {
			t.Errorf("duration(%d) = %q, want %q", in, got, want)
		}
	}
}
