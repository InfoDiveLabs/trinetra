package errlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)

func rec(id string, min int, mods ...func(*Record)) Record {
	r := Record{
		Time:      t0.Add(time.Duration(min) * time.Minute).Format(time.RFC3339Nano),
		Level:     LevelWarn,
		Component: "core",
		ErrID:     id,
		Msg:       "msg " + id,
		Host:      "h1",
		Version:   "0.8.0",
		Count:     1,
	}
	for _, m := range mods {
		m(&r)
	}
	return r
}

func writeFile(t *testing.T, dir, name string, recs ...Record) {
	t.Helper()
	var b bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func groups(t *testing.T, dir string, q Query) []Group {
	t.Helper()
	gs, err := Groups(dir, q)
	if err != nil {
		t.Fatal(err)
	}
	return gs
}

func ids(gs []Group) string {
	var s []string
	for _, g := range gs {
		s = append(s, g.ErrID)
	}
	return strings.Join(s, ",")
}

func TestGroupsSumCountsAcrossRotatedFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".2", rec("a", 1))
	writeFile(t, dir, FileName+".1", rec("a", 2, func(r *Record) { r.Count = 999; r.Host = "h2" }))
	writeFile(t, dir, FileName, rec("a", 3, func(r *Record) { r.Msg = "newest"; r.Level = LevelError; r.Component = "web" }))

	gs := groups(t, dir, Query{})
	if len(gs) != 1 {
		t.Fatalf("%d groups", len(gs))
	}
	g := gs[0]
	if g.Count != 1001 {
		t.Fatalf("count %d", g.Count)
	}
	if !g.First.Equal(t0.Add(time.Minute)) || !g.Last.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("first %v last %v", g.First, g.Last)
	}
	if g.Msg != "newest" || g.Level != LevelError || g.Component != "web" {
		t.Fatalf("newest fields %+v", g)
	}
	if !reflect.DeepEqual(g.Hosts, []string{"h1", "h2"}) || g.Panic {
		t.Fatalf("hosts %v panic %v", g.Hosts, g.Panic)
	}
}

func TestGroupsFilters(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName,
		rec("old", 1),
		rec("new", 10),
		rec("other", 11, func(r *Record) { r.Host = "h2" }),
		rec("plug", 12, func(r *Record) { r.Component = "plugin:uptime" }),
		rec("plugs", 13, func(r *Record) { r.Component = "plugins" }),
		rec("bare", 14, func(r *Record) { r.Component = "plugin" }),
	)
	if got := ids(groups(t, dir, Query{Since: t0.Add(10 * time.Minute)})); got != "bare,plugs,plug,other,new" {
		t.Fatalf("since: %s", got)
	}
	if got := ids(groups(t, dir, Query{Host: "h2"})); got != "other" {
		t.Fatalf("host: %s", got)
	}
	if got := ids(groups(t, dir, Query{Component: "plugin"})); got != "bare,plug" {
		t.Fatalf("component: %s", got)
	}
	if got := ids(groups(t, dir, Query{Component: "plugin:uptime"})); got != "plug" {
		t.Fatalf("exact component: %s", got)
	}
}

func TestGroupsSinceCountsOnlyNewRecords(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName, rec("a", 1, func(r *Record) { r.Count = 50 }), rec("a", 20, func(r *Record) { r.Count = 2 }))
	gs := groups(t, dir, Query{Since: t0.Add(10 * time.Minute)})
	if len(gs) != 1 || gs[0].Count != 2 || !gs[0].First.Equal(t0.Add(20*time.Minute)) {
		t.Fatalf("%+v", gs)
	}
}

func TestGroupsOrderAndLimit(t *testing.T) {
	dir := t.TempDir()
	var recs []Record
	for i := 0; i < 600; i++ {
		recs = append(recs, rec(fmt.Sprintf("e%03d", i), i))
	}
	recs = append(recs, rec("e000", 1000))
	writeFile(t, dir, FileName, recs...)

	gs := groups(t, dir, Query{})
	if len(gs) != 500 {
		t.Fatalf("default limit: %d", len(gs))
	}
	if gs[0].ErrID != "e000" || gs[1].ErrID != "e599" || gs[499].ErrID != "e101" {
		t.Fatalf("order: %s %s %s", gs[0].ErrID, gs[1].ErrID, gs[499].ErrID)
	}
	if got := ids(groups(t, dir, Query{Limit: 3})); got != "e000,e599,e598" {
		t.Fatalf("limit 3: %s", got)
	}
}

func TestGroupsHostsCapped(t *testing.T) {
	dir := t.TempDir()
	var recs []Record
	for i := 0; i < 30; i++ {
		recs = append(recs, rec("a", i, func(r *Record) { r.Host = fmt.Sprintf("h%02d", 29-i) }))
	}
	writeFile(t, dir, FileName, recs...)
	g := groups(t, dir, Query{})[0]
	if len(g.Hosts) != 20 || g.Hosts[0] != "h00" || g.Hosts[19] != "h19" {
		t.Fatalf("hosts %v", g.Hosts)
	}
}

func TestGroupJSON(t *testing.T) {
	d := Detail{Group: Group{ErrID: "a", Hosts: []string{"h1"}, Count: 2, First: t0, Last: t0, Panic: true}}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"err_id":"a"`, `"component":`, `"level":`, `"msg":`, `"hosts":["h1"]`, `"count":2`,
		`"first":"2026-12-11T03:00:00Z"`, `"last":"2026-12-11T03:00:00Z"`, `"panic":true`, `"latest":{`, `"recent":`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestGetPrefersRecordWithStack(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".1", rec("a", 1), rec("a", 2, func(r *Record) { r.Stack = "goroutine 1"; r.Msg = "with stack" }))
	writeFile(t, dir, FileName, rec("a", 3), rec("b", 4, func(r *Record) { r.Stack = "other" }))

	d, ok, err := Get(dir, "a")
	if err != nil || !ok {
		t.Fatalf("ok %v err %v", ok, err)
	}
	if d.Latest.Msg != "with stack" || !d.Panic || d.Count != 3 {
		t.Fatalf("%+v", d)
	}

	writeFile(t, dir, FileName+".1", rec("a", 1), rec("a", 2, func(r *Record) { r.Msg = "middle" }))
	d, _, _ = Get(dir, "a")
	if d.Latest.Time != rec("a", 3).Time || d.Panic {
		t.Fatalf("no stack: %+v", d.Latest)
	}
}

func TestGetRecentIsNewestFive(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".1", rec("a", 1), rec("a", 2), rec("a", 3), rec("a", 4))
	writeFile(t, dir, FileName, rec("a", 5), rec("b", 9), rec("a", 6), rec("a", 7))

	d, ok, err := Get(dir, "a")
	if err != nil || !ok {
		t.Fatalf("ok %v err %v", ok, err)
	}
	var got []string
	for _, r := range d.Recent {
		got = append(got, r.Time)
	}
	var want []string
	for _, m := range []int{7, 6, 5, 4, 3} {
		want = append(want, rec("a", m).Time)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recent %v\nwant %v", got, want)
	}
	if d.Count != 7 || !d.First.Equal(t0.Add(time.Minute)) || !d.Last.Equal(t0.Add(7*time.Minute)) {
		t.Fatalf("%+v", d.Group)
	}
}

func TestGetUnknownID(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName, rec("a", 1))
	d, ok, err := Get(dir, "zzz")
	if ok || err != nil || d.ErrID != "" {
		t.Fatalf("%+v %v %v", d, ok, err)
	}
}

func TestScanSkipsGarbage(t *testing.T) {
	dir := t.TempDir()
	good1, _ := json.Marshal(rec("a", 1))
	good2, _ := json.Marshal(rec("b", 2))
	var b bytes.Buffer
	b.Write(good1)
	b.WriteString("\n{\"time\":\n")
	b.Write(bytes.Repeat([]byte("x"), 300<<10))
	b.WriteString("\n\x00\x00\x00\x00\n")
	b.Write(good2)
	b.WriteString("\n")
	if err := os.WriteFile(filepath.Join(dir, FileName), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.ErrID); return true }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("got %v", got)
	}
}

func TestScanTornAndPaddedLines(t *testing.T) {
	dir := t.TempDir()
	good1, _ := json.Marshal(rec("a", 1))
	good2, _ := json.Marshal(rec("b", 2))
	good3, _ := json.Marshal(rec("c", 3))
	var b bytes.Buffer
	b.WriteString("\x00\x00\x00")
	b.Write(good1)
	b.WriteString("\n")
	b.Write(good2)
	b.WriteString("\n")
	b.Write(good3[:len(good3)/2])
	if err := os.WriteFile(filepath.Join(dir, FileName), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.ErrID); return true }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("got %v", got)
	}
}

func TestScanOrderAndStop(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".3", rec("3", 1))
	writeFile(t, dir, FileName+".2", rec("2", 2))
	writeFile(t, dir, FileName+".1", rec("1", 3))
	writeFile(t, dir, FileName, rec("0", 4), rec("x", 5))
	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.ErrID); return r.ErrID != "0" }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "3,2,1,0" {
		t.Fatalf("got %v", got)
	}
}

func TestScanSkipsNonRegular(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".1", rec("a", 1))
	if err := os.Symlink(filepath.Join(dir, FileName+".1"), filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.ErrID); return true }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a" {
		t.Fatalf("got %v", got)
	}
}

func TestMissingDirIsEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nope")
	if err := Scan(dir, func(Record) bool { t.Fatal("called"); return true }); err != nil {
		t.Fatal(err)
	}
	if gs, err := Groups(dir, Query{}); err != nil || len(gs) != 0 {
		t.Fatalf("%v %v", gs, err)
	}
	if _, ok, err := Get(dir, "a"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if n, err := Summary(dir, time.Time{}); n != 0 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
}

func TestSummaryCounts(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".1", rec("a", 1, func(r *Record) { r.Count = 100 }))
	writeFile(t, dir, FileName, rec("a", 5, func(r *Record) { r.Count = 3 }), rec("b", 6), rec("c", 4))
	n, err := Summary(dir, t0.Add(5*time.Minute))
	if err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestJournalRoundTrip(t *testing.T) {
	clk := newClock()
	j := openTest(t, Options{Now: clk.Now, Host: "h1"})
	j.Write(Record{Component: "web", Msg: "request 1 failed"})
	j.Write(Record{Component: "web", Msg: "request 2 failed"})
	j.Close()
	gs := groups(t, j.Dir(), Query{})
	if len(gs) != 1 || gs[0].Count != 2 || gs[0].Component != "web" {
		t.Fatalf("%+v", gs)
	}
}

func TestGroupsClampsCountAndSkipsEmptyHost(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName, rec("a", 1, func(r *Record) { r.Host = ""; r.Count = 0 }), rec("a", 2, func(r *Record) { r.Count = -5 }))
	g := groups(t, dir, Query{})[0]
	if g.Count != 2 || !reflect.DeepEqual(g.Hosts, []string{"h1"}) {
		t.Fatalf("%+v", g)
	}
}

func TestScanSkipsUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads mode 000 files")
	}
	dir := t.TempDir()
	writeFile(t, dir, FileName+".1", rec("old", 1))
	writeFile(t, dir, FileName, rec("new", 2))
	if err := os.Chmod(filepath.Join(dir, FileName+".1"), 0); err != nil {
		t.Fatal(err)
	}
	if gs := groups(t, dir, Query{}); ids(gs) != "new" {
		t.Fatalf("groups %s", ids(gs))
	}
	if err := os.Chmod(filepath.Join(dir, FileName), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Groups(dir, Query{}); err == nil {
		t.Fatal("no error when every file is unreadable")
	}
}

func TestScanOpensEveryFileBeforeReading(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName+".2", rec("2", 1))
	writeFile(t, dir, FileName+".1", rec("1", 2))
	writeFile(t, dir, FileName, rec("0", 3))
	files, err := openAll(dir)
	if err != nil {
		t.Fatal(err)
	}
	rotate(filepath.Join(dir, FileName), defaultKeep)
	writeFile(t, dir, FileName, rec("new", 4))
	var got []string
	readAll(files, func(e timed) bool { got = append(got, e.r.ErrID); return true })
	if strings.Join(got, ",") != "2,1,0" {
		t.Fatalf("a rotation after the files were opened changed the read: %v", got)
	}
}

func TestScanReadsALinkedFileOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, FileName, rec("0", 1))
	if err := os.Link(filepath.Join(dir, FileName), filepath.Join(dir, FileName+".1")); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.ErrID); return true }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "0" {
		t.Fatalf("got %v", got)
	}
}

func TestHostsCappedOnInsert(t *testing.T) {
	var a agg
	for i := 999; i >= 0; i-- {
		a.add(timed{r: rec("a", 0, func(r *Record) { r.Host = fmt.Sprintf("h%03d", i) }), t: t0})
	}
	if len(a.hosts) > maxHosts {
		t.Fatalf("%d hosts held", len(a.hosts))
	}
	g := a.group()
	if len(g.Hosts) != maxHosts || g.Hosts[0] != "h000" || g.Hosts[maxHosts-1] != "h019" {
		t.Fatalf("hosts %v", g.Hosts)
	}
}
