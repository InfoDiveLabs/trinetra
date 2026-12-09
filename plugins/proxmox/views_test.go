package main

import (
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func fullView(t testing.TB) *view {
	t.Helper()
	d := &Data{PVE: pveFromFixtures(t), PBS: pbsFromFixtures(t), At: fixedClock()}
	var sel selector
	picked, lim := sel.pick(d.PVE.Guests, nil)
	_, lim = buildSeries(&d.PVE, picked, lim)
	return &view{Data: d, Picked: picked, Lim: lim, Now: fixedClock()}
}

func find(ws []protocol.Widget, title string) *protocol.Widget {
	for i := range ws {
		if ws[i].Title == title {
			return &ws[i]
		}
	}
	return nil
}

func TestClusterPage(t *testing.T) {
	v := fullView(t)
	v.Data.PVE.Nodes[1] = Node{Name: "pve2", Status: "offline"}
	ws := clusterPage(v)
	for _, w := range ws {
		if w.Table != nil {
			for i, r := range w.Table.Rows {
				if len(r) != len(w.Table.Columns) {
					t.Fatalf("%s row %d has %d cells for %d columns", w.Title, i, len(r), len(w.Table.Columns))
				}
			}
		}
	}
	nodes := find(ws, "Nodes")
	if nodes == nil || len(nodes.Status.Items) != 2 || nodes.Status.Items[0].State != "up" || nodes.Status.Items[1].State != "down" {
		t.Fatalf("nodes = %+v", nodes)
	}
	if d := nodes.Status.Items[0].Detail; !strings.Contains(d, "CPU 8.7%") || !strings.Contains(d, "30%") || !strings.Contains(d, "30d") {
		t.Errorf("node detail = %q", d)
	}
	guests := find(ws, "Guests")
	if guests == nil || len(guests.Table.Rows) != 4 {
		t.Fatalf("guests = %+v", guests)
	}
	first := guests.Table.Rows[0]
	if first[0] != "101" || first[4] != "running" {
		t.Errorf("guests are sorted busiest running first, got %v", first)
	}
	var web []string
	for _, r := range guests.Table.Rows {
		if r[0] == "100" {
			web = r
		}
	}
	want := []string{"100", "web01", "qemu", "pve1", "running", "4.1%", "50%", "10d"}
	if strings.Join(web, "|") != strings.Join(want, "|") {
		t.Errorf("row = %v, want %v", web, want)
	}
	st := find(ws, "Storage")
	if st == nil || len(st.Table.Rows) != 4 {
		t.Fatalf("storage = %+v", st)
	}
	if bk := find(ws, "Recent backups"); bk == nil || len(bk.Table.Rows) != 7 || bk.Table.Rows[0][2] != "vm/555" {
		t.Fatalf("backups = %+v", bk)
	}
	if ds := find(ws, "Backup datastores"); ds == nil || len(ds.Table.Rows) != 2 {
		t.Fatalf("datastores = %+v", ds)
	}
	if f := find(ws, "Failed backup tasks"); f == nil || len(f.Table.Rows) != 2 {
		t.Fatalf("failed = %+v", f)
	}
	if ch := find(ws, "Guest CPU"); ch == nil || len(ch.Timeseries.Series) != 3 || ch.Timeseries.Series[0].Label == "" {
		t.Fatalf("cpu chart = %+v", ch)
	}
	if find(ws, "Node CPU") == nil {
		t.Fatal("node chart missing")
	}
}

func TestClusterPageShowsErrorsAndLimits(t *testing.T) {
	v := fullView(t)
	v.Problems = []string{"PVE nodes: authentication failed (HTTP 401)"}
	v.Lim.GuestsTotal, v.Lim.GuestsShown = 500, 40
	ws := clusterPage(v)
	n := find(ws, "Notes")
	if n == nil || ws[0].Title != "Notes" || !strings.Contains(n.Text.Text, "authentication failed") || !strings.Contains(n.Text.Text, "40 of 500") {
		t.Fatalf("notes = %+v", n)
	}
}

func TestClusterPageCapsRows(t *testing.T) {
	v := fullView(t)
	v.Data.PVE = bigPVE(900, 3, 2)
	ws := clusterPage(v)
	g := find(ws, "Guests")
	if len(g.Table.Rows) != protocol.MaxTableRows {
		t.Fatalf("rows = %d", len(g.Table.Rows))
	}
	n := find(ws, "Notes")
	if n == nil || !strings.Contains(n.Text.Text, "500 of 900 guests") {
		t.Fatalf("notes = %+v", n)
	}
}

func TestOverviewPanel(t *testing.T) {
	v := fullView(t)
	ws := overviewPanel(v)
	stats := map[string]*protocol.StatWidget{}
	for _, w := range ws {
		if w.Stat != nil {
			stats[w.Title] = w.Stat
		}
	}
	if s := stats["Guests running"]; s == nil || s.Value != "2 of 4" && s.Value != "3 of 4" {
		t.Fatalf("guests stat = %+v", s)
	}
	if s := stats["Nodes online"]; s == nil || s.Value != "2 of 2" || s.Tone != "ok" {
		t.Fatalf("nodes stat = %+v", s)
	}
	if s := stats["Fullest storage"]; s == nil || s.Value != "88%" || s.Tone != "ok" {
		t.Fatalf("storage stat = %+v", s)
	}
	if s := stats["Backup problems"]; s == nil || s.Value != "3" || s.Tone != "crit" && s.Tone != "warn" {
		t.Fatalf("backup stat = %+v", s)
	}
	if len(ws) != 4 {
		t.Fatalf("panel has %d widgets, want the 4 stats", len(ws))
	}
	for _, w := range ws {
		if w.Kind != protocol.WidgetStat {
			t.Fatalf("panel carries a %s widget %q", w.Kind, w.Title)
		}
	}
	v.Data.PVE.Nodes[0].Online = false
	for _, w := range overviewPanel(v) {
		if w.Title == "Nodes online" && w.Stat.Tone != "crit" {
			t.Fatalf("offline node tone = %q", w.Stat.Tone)
		}
	}
}

func TestEmptyViews(t *testing.T) {
	if ws := clusterPage(nil); len(ws) != 1 || ws[0].Kind != protocol.WidgetText {
		t.Fatalf("nil view = %+v", ws)
	}
	empty := &view{Data: &Data{}, Now: time.Unix(fixedNow, 0)}
	if ws := clusterPage(empty); len(ws) != 1 || ws[0].Kind != protocol.WidgetText {
		t.Fatalf("empty view = %+v", ws)
	}
	if ws := overviewPanel(empty); len(ws) != 1 || ws[0].Kind != protocol.WidgetText {
		t.Fatalf("empty panel = %+v", ws)
	}
}

func TestFormatHelpers(t *testing.T) {
	for in, want := range map[float64]string{0: "-", 59: "<1m", 3600: "1h 0m", 90061: "1d 1h", 864321: "10d", 2592000: "30d"} {
		if got := uptimeText(in); got != want {
			t.Errorf("uptimeText(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{0: "0 B", 1536: "1.5 KiB", 5368709120: "5.0 GiB", 1.5e12: "1.4 TiB"} {
		if got := bytesText(in); got != want {
			t.Errorf("bytesText(%v) = %q, want %q", in, got, want)
		}
	}
	if got := ageText(50 * 3600); got != "2d 2h" {
		t.Errorf("ageText = %q", got)
	}
}
