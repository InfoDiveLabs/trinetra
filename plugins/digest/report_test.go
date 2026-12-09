package main

import (
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	t0   = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1   = t0.Add(7 * 24 * time.Hour)
	hour = int64(3600)
)

func rec(key, sev, kind string, at int64) protocol.AlertRecord {
	return protocol.AlertRecord{Key: key, Severity: sev, Kind: kind, Time: at}
}

func input(h ...protocol.AlertRecord) Input {
	return Input{Start: t0, End: t1, Loc: time.UTC, Label: "weekly", Hist: h}
}

func TestPairIncidents(t *testing.T) {
	s := t0.Unix()
	e := t1.Unix()
	inc := PairIncidents([]protocol.AlertRecord{
		rec("a", "critical", "fire", s+10*hour),
		rec("a", "critical", "recover", s+12*hour),
		rec("b", "warning", "recover", s+3*hour),
		rec("c", "critical", "fire", s+100*hour),
		rec("d", "warning", "fire", s+20*hour),
		rec("d", "warning", "fire", s+21*hour),
		rec("d", "warning", "recover", s+22*hour),
		rec("x", "info", "report", s+5*hour),
	}, s, e)
	got := map[string]Incident{}
	for _, i := range inc {
		got[i.Key] = i
	}
	if len(inc) != 4 {
		t.Fatalf("incidents = %+v", inc)
	}
	if a := got["a"]; a.From != s+10*hour || a.To != s+12*hour || a.Open {
		t.Errorf("a = %+v", a)
	}
	if b := got["b"]; b.From != s || b.To != s+3*hour {
		t.Errorf("recover without a fire should start at the period start: %+v", b)
	}
	if c := got["c"]; c.To != e || !c.Open {
		t.Errorf("open incident should run to the period end: %+v", c)
	}
	if d := got["d"]; d.From != s+20*hour || d.To != s+22*hour {
		t.Errorf("duplicate fire must not restart the incident: %+v", d)
	}
}

func TestPairIncidentsOrderIndependent(t *testing.T) {
	s := t0.Unix()
	newestFirst := []protocol.AlertRecord{
		rec("a", "critical", "recover", s+12*hour),
		rec("a", "critical", "fire", s+10*hour),
	}
	inc := PairIncidents(newestFirst, s, t1.Unix())
	if len(inc) != 1 || inc[0].To-inc[0].From != 2*hour {
		t.Fatalf("incidents = %+v", inc)
	}
}

func TestReportContent(t *testing.T) {
	s := t0.Unix()
	h := []protocol.AlertRecord{
		rec("cpu", "warning", "fire", s+1*hour),
		rec("cpu", "warning", "recover", s+2*hour),
		rec("cpu", "warning", "fire", s+3*hour),
		rec("cpu", "warning", "recover", s+4*hour),
		rec("docker:db", "critical", "fire", s+10*hour),
		rec("docker:db", "critical", "recover", s+16*hour),
		rec("disk:/", "critical", "fire", s+150*hour),
	}
	in := input(h...)
	in.Disks = []DiskChange{{Mount: "/", From: 60, To: 66.5}}
	out := Build(in)
	for _, want := range []string{
		"weekly report",
		"1 Dec 2026 09:00",
		"Alerts fired: 4 (2 critical, 2 warning)",
		"cpu: 2 fires",
		"Longest incident: disk:/ (critical), 18h 00m, still open at the end of the period",
		"/: 60.0% to 66.5% (+6.5 points)",
		"db: 1 down event",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\nNode ") {
		t.Errorf("single host report lists nodes:\n%s", out)
	}
}

func TestAvailabilityLocal(t *testing.T) {
	s := t0.Unix()
	h := []protocol.AlertRecord{
		rec("disk:/", "critical", "fire", s+24*hour),
		rec("disk:/", "critical", "recover", s+48*hour),
		rec("net", "critical", "fire", s+36*hour),
		rec("net", "critical", "recover", s+60*hour),
		rec("cpu", "warning", "fire", s+70*hour),
		rec("cpu", "warning", "recover", s+90*hour),
	}
	out := Build(input(h...))
	// critical open from +24h to +60h = 36h of 168h
	if !strings.Contains(out, "This host: 78.57%") {
		t.Errorf("availability wrong (overlap must be counted once, warnings ignored):\n%s", out)
	}
}

func TestAvailabilityClampedToDataStart(t *testing.T) {
	s := t0.Unix()
	in := input(
		rec("disk:/", "critical", "fire", s+10*hour),
		rec("disk:/", "critical", "recover", s+90*hour),
	)
	in.DataFrom = t0.Add(84 * time.Hour)
	out := Build(in)
	// the incident is clipped to the 84h of recorded time: 6h of 84h open
	for _, want := range []string{"Availability since 4 Dec 21:00 UTC", "This host: 92.86%"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	in.DataFrom = time.Time{}
	if out := Build(in); strings.Contains(out, "since") {
		t.Errorf("unclamped report says since:\n%s", out)
	}
	in.DataFrom = t0.Add(-time.Hour)
	if out := Build(in); strings.Contains(out, "since") {
		t.Errorf("data before the period clamps:\n%s", out)
	}
}

func TestAvailabilityPerNode(t *testing.T) {
	s := t0.Unix()
	in := input(
		rec("fleet:node:n2:down", "critical", "fire", s+0),
		rec("fleet:node:n2:down", "critical", "recover", s+84*hour),
		rec("disk:/", "critical", "fire", s+10*hour),
		rec("disk:/", "critical", "recover", s+11*hour),
	)
	in.Nodes = []protocol.NodeSummary{{ID: "n1", Name: "master", Self: true}, {ID: "n2", Name: "db-1"}, {ID: "n3", Name: "web-1"}}
	out := Build(in)
	for _, want := range []string{"master: 99.40%", "db-1: 50.00%", "web-1: 100.00%"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
}

func TestEmptyHistory(t *testing.T) {
	out := Build(input())
	for _, want := range []string{"This host: 100.00%", "Alerts fired: 0", "Longest incident: none"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
}

func TestTopFiveNoisiest(t *testing.T) {
	var h []protocol.AlertRecord
	s := t0.Unix()
	for k := 0; k < 8; k++ {
		for n := 0; n <= k; n++ {
			h = append(h, rec("k"+string(rune('a'+k)), "warning", "fire", s+int64(n+k)*60))
		}
	}
	out := Build(input(h...))
	if !strings.Contains(out, "kh: 8") || strings.Contains(out, "ka: 1") || strings.Contains(out, "kc: 3") {
		t.Errorf("top five wrong:\n%s", out)
	}
}

func TestCapAt4KiBTrimsLowerSectionsFirst(t *testing.T) {
	var h []protocol.AlertRecord
	s := t0.Unix()
	for i := 0; i < 400; i++ {
		h = append(h, rec("docker:container-with-a-long-name-"+strings.Repeat("x", 20)+string(rune('a'+i%26))+string(rune('a'+i/26)), "warning", "fire", s+int64(i)*60))
	}
	in := input(h...)
	for i := 0; i < 80; i++ {
		in.Nodes = append(in.Nodes, protocol.NodeSummary{ID: "n" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Name: "node-number-" + string(rune('a'+i%26)) + string(rune('a'+i/26))})
	}
	for i := 0; i < 40; i++ {
		in.Disks = append(in.Disks, DiskChange{Mount: "/mnt/disk-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), From: 1, To: 2})
	}
	out := Build(in)
	if len(out) > MaxReport {
		t.Fatalf("report is %d bytes", len(out))
	}
	if !strings.Contains(out, "Trimmed") {
		t.Errorf("no truncation note:\n%s", out)
	}
	if !strings.Contains(out, "Alerts fired: 400") {
		t.Errorf("a high-priority section was lost:\n%s", out)
	}
}

func TestTrimDropsLastSectionsFirst(t *testing.T) {
	secs := []section{{"A", "aaaa\n"}, {"B", "bbbb\n"}, {"C", strings.Repeat("c", 300) + "\n"}, {"D", strings.Repeat("d", 300) + "\n"}}
	out := join(secs, 120)
	if !strings.Contains(out, "aaaa") || !strings.Contains(out, "bbbb") || strings.Contains(out, "ccc") || strings.Contains(out, "ddd") {
		t.Errorf("trim kept the wrong sections:\n%s", out)
	}
	if !strings.Contains(out, "Trimmed to fit: C, D") || len(out) > 120 {
		t.Errorf("note or size wrong (%d):\n%s", len(out), out)
	}
}

func TestTrimCutsAnOversizedFirstSection(t *testing.T) {
	out := join([]section{{"A", strings.Repeat("line of text\n", 100)}}, 200)
	if len(out) > 200 || !strings.Contains(out, "Trimmed") {
		t.Errorf("size %d:\n%s", len(out), out)
	}
}

func TestHistoryCapNoted(t *testing.T) {
	in := input()
	in.HistCapped = true
	if out := Build(in); !strings.Contains(out, "alert history was cut off") {
		t.Errorf("cap not noted:\n%s", out)
	}
}

func TestNoDiskData(t *testing.T) {
	if out := Build(input()); !strings.Contains(out, "Disk growth: no data") {
		t.Errorf("lacks disk no-data line:\n%s", out)
	}
}
