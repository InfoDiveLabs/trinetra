package trinetra

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

type errClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *errClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *errClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestErrorsAPI(t *testing.T) (*errorsAPI, *errlog.Journal, *errClock) {
	t.Helper()
	clk := &errClock{t: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "me", Version: "v9", Now: clk.now})
	t.Cleanup(j.Close)
	return newErrorsAPI(j, "me", clk.now), j, clk
}

func closedRecords(t *testing.T, j *errlog.Journal) []errlog.Record {
	t.Helper()
	j.Close()
	var out []errlog.Record
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { out = append(out, r); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReportForcesComponentAndHost(t *testing.T) {
	api, j, clk := newTestErrorsAPI(t)
	ts := clk.now().Format(time.RFC3339Nano)
	recs := []core.ErrorRecord{
		{Time: ts, Level: errlog.LevelError, Component: "daemon", Host: "evil", Msg: "daemon spoof", ErrID: "not an id", Count: 500, Version: "v0"},
		{Time: ts, Level: errlog.LevelWarn, Component: "web:render", Host: "evil", Msg: "render failed password=hunter2hunter2", ErrID: "0123456789ab"},
		{Time: ts, Level: "DEBUG", Component: "webby", Host: "evil", Msg: "ctl\x1b[31m", Fields: map[string]string{"stderr_tail": "x", "page": "/a"}},
	}
	if err := api.Report(recs); err != nil {
		t.Fatal(err)
	}
	got := closedRecords(t, j)
	if len(got) != 3 {
		t.Fatalf("records %+v", got)
	}
	byMsg := map[string]errlog.Record{}
	for _, r := range got {
		want := 1
		if r.Msg == "daemon spoof" {
			want = 500
		}
		if r.Host != "me" || r.Version != "v9" || r.Count != want {
			t.Errorf("host/version/count not forced: %+v", r)
		}
		byMsg[r.Msg] = r
	}
	spoof := byMsg["daemon spoof"]
	if spoof.Component != "web" || spoof.ErrID == "not an id" || len(spoof.ErrID) != 12 {
		t.Errorf("spoofed record %+v", spoof)
	}
	var render errlog.Record
	for m, r := range byMsg {
		if strings.HasPrefix(m, "render failed") {
			render = r
		}
	}
	if render.Component != "web:render" || render.ErrID != "0123456789ab" {
		t.Errorf("web:render record %+v", render)
	}
	if strings.Contains(render.Msg, "hunter2") {
		t.Errorf("secret not redacted: %q", render.Msg)
	}
	ctl := byMsg["ctl[31m"]
	if ctl.Component != "web" || ctl.Level != errlog.LevelWarn {
		t.Errorf("third record %+v (all %+v)", ctl, byMsg)
	}
	if _, ok := ctl.Fields["stderr_tail"]; ok || ctl.Fields["page"] != "/a" {
		t.Errorf("fields %+v", ctl.Fields)
	}
}

func TestReportCaps(t *testing.T) {
	api, j, clk := newTestErrorsAPI(t)
	batch := func(n int, msg string) []core.ErrorRecord {
		out := make([]core.ErrorRecord, n)
		for i := range out {
			out[i] = core.ErrorRecord{Level: errlog.LevelWarn, Component: "web", Msg: msg}
		}
		return out
	}
	if err := api.Report(batch(51, "too many")); err == nil {
		t.Fatal("51 records accepted")
	}
	for range 12 {
		if err := api.Report(batch(50, "rec")); err != nil {
			t.Fatal(err)
		}
	}
	if err := api.Report(batch(1, "rec")); err != nil {
		t.Fatal(err)
	}
	if api.dropped != 1 {
		t.Fatalf("dropped = %d", api.dropped)
	}
	clk.add(61 * time.Second)
	if err := api.Report(batch(1, "rec")); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	warnings := 0
	for _, r := range closedRecords(t, j) {
		counts[r.Msg] += r.Count
		if strings.Contains(r.Msg, "dropped") {
			warnings++
			if !strings.Contains(r.Msg, "1 forwarded") {
				t.Errorf("warning %q", r.Msg)
			}
		}
	}
	if counts["too many"] != 0 || counts["rec"] != 601 || warnings != 1 {
		t.Fatalf("counts %v warnings %d", counts, warnings)
	}
}

func TestErrorsAPIGetUnknownIsNotFound(t *testing.T) {
	api, _, _ := newTestErrorsAPI(t)
	if _, err := api.Get("0123456789ab"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Get: %v", err)
	}
	if _, err := api.Crash("crash-nope.json"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Crash: %v", err)
	}
	if _, err := api.Crash("../journal.jsonl"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Crash traversal: %v", err)
	}
}

func TestGroupsCachedForFiveSeconds(t *testing.T) {
	api, j, clk := newTestErrorsAPI(t)
	if err := j.WriteSync(errlog.Record{Level: errlog.LevelWarn, Component: "web", Msg: "one"}); err != nil {
		t.Fatal(err)
	}
	g1, err := api.Groups(core.ErrorQuery{})
	if err != nil || len(g1) != 1 {
		t.Fatalf("Groups %v %v", g1, err)
	}
	if err := j.WriteSync(errlog.Record{Level: errlog.LevelWarn, Component: "web", Msg: "two"}); err != nil {
		t.Fatal(err)
	}
	if g, _ := api.Groups(core.ErrorQuery{}); len(g) != 1 {
		t.Fatalf("cache missed: %d groups", len(g))
	}
	if g, _ := api.Groups(core.ErrorQuery{Component: "web"}); len(g) != 2 {
		t.Fatalf("filtered query served from cache: %d groups", len(g))
	}
	clk.add(5 * time.Second)
	if g, _ := api.Groups(core.ErrorQuery{}); len(g) != 2 {
		t.Fatalf("cache not expired: %d groups", len(g))
	}
}

func TestReportRewrittenComponentGetsNewErrID(t *testing.T) {
	api, j, _ := newTestErrorsAPI(t)
	for _, c := range []string{"stdlog", "daemon"} {
		id := errlog.ErrID(c, "lib line", "")
		if err := api.Report([]core.ErrorRecord{{Level: errlog.LevelWarn, Component: c, Msg: "lib line", ErrID: id}}); err != nil {
			t.Fatal(err)
		}
	}
	want := errlog.ErrID("web", "lib line", "")
	total := 0
	for _, r := range closedRecords(t, j) {
		if r.ErrID != want || r.Component != "web" {
			t.Fatalf("record %+v, want web id %s", r, want)
		}
		total += r.Count
	}
	if total != 2 {
		t.Fatalf("count %d", total)
	}
}

func TestReportFoldedCountCostsOneAndIsCapped(t *testing.T) {
	api, j, _ := newTestErrorsAPI(t)
	recs := []core.ErrorRecord{
		{Level: errlog.LevelWarn, Component: "stdlog", Msg: "http: URL query contains semicolon", Count: 5000},
		{Level: errlog.LevelWarn, Component: "web", Msg: "huge", Count: 1 << 40},
	}
	if err := api.Report(recs); err != nil {
		t.Fatal(err)
	}
	if api.accepted != 2 {
		t.Fatalf("budget used %d", api.accepted)
	}
	counts := map[string]int{}
	for _, r := range closedRecords(t, j) {
		counts[r.Msg] += r.Count
	}
	if counts["http: URL query contains semicolon"] != 5000 || counts["huge"] != reportMaxCount {
		t.Fatalf("counts %v", counts)
	}
}
