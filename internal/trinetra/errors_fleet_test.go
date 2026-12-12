package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	nodeA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	nodeB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeNamer map[string]string

func (f fakeNamer) Get(id string) (fleet.Node, bool) {
	n, ok := f[id]
	return fleet.Node{ID: id, Name: n}, ok
}

var masterNow = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func masterJournal(t *testing.T) *errlog.Journal {
	t.Helper()
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "master-1", Now: func() time.Time { return masterNow }})
	t.Cleanup(j.Close)
	return j
}

func childRec(i int, mod func(*errlog.Record)) json.RawMessage {
	r := errlog.Record{
		Time: masterNow.Add(-time.Hour + time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano), Level: errlog.LevelError,
		Component: "collector", ErrID: fmt.Sprintf("%012x", i), Msg: fmt.Sprintf("boom %d", i), Host: "child", Count: 1,
	}
	if mod != nil {
		mod(&r)
	}
	b, _ := json.Marshal(r)
	return b
}

func batch(from, n int, mod func(*errlog.Record)) fleet.ErrorsData {
	var d fleet.ErrorsData
	for i := from; i < from+n; i++ {
		d.Records = append(d.Records, childRec(i, mod))
	}
	return d
}

func stored(t *testing.T, j *errlog.Journal) []errlog.Record {
	t.Helper()
	j.Flush(5 * time.Second)
	var out []errlog.Record
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { out = append(out, r); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

func byHost(rs []errlog.Record, host string) []errlog.Record {
	var out []errlog.Record
	for _, r := range rs {
		if r.Host == host {
			out = append(out, r)
		}
	}
	return out
}

func dropWarnings(rs []errlog.Record) []errlog.Record {
	var out []errlog.Record
	for _, r := range rs {
		if r.Component == "fleet" && strings.Contains(r.Msg, "dropped") {
			out = append(out, r)
		}
	}
	return out
}

func TestMasterOverridesHost(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("master-1")
	reg := fakeNamer{nodeA: "web-1", nodeB: "MASTER-1"}
	const nodeC = "cccccccccccccccccccccccccccccccc"
	claim := func(r *errlog.Record) { r.Host = "master-1"; r.Fields = map[string]string{"node_id": nodeB} }
	ingestChildErrors(j, reg, lim, nodeA, batch(0, 1, claim), masterNow)
	ingestChildErrors(j, reg, lim, nodeB, batch(1, 1, claim), masterNow)
	ingestChildErrors(j, reg, lim, nodeC, batch(2, 1, claim), masterNow)
	rs := stored(t, j)
	if len(rs) != 3 {
		t.Fatalf("stored %+v", rs)
	}
	want := map[string]string{nodeA: "web-1", nodeB: nodeB, nodeC: nodeC}
	for _, r := range rs {
		id := r.Fields["node_id"]
		if want[id] == "" || r.Host != want[id] || r.Host == "master-1" {
			t.Errorf("record %+v", r)
		}
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("missing nodes %v", want)
	}
}

func TestMasterKeepsNodeIDWithFullFields(t *testing.T) {
	j := masterJournal(t)
	full := func(r *errlog.Record) {
		r.Fields = map[string]string{}
		for i := 0; i < 40; i++ {
			r.Fields[fmt.Sprintf("a%02d", i)] = "v"
		}
	}
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(0, 1, full), masterNow)
	rs := stored(t, j)
	if len(rs) != 1 || rs[0].Fields["node_id"] != nodeA || len(rs[0].Fields) > errlog.MaxFields {
		t.Fatalf("stored %+v", rs)
	}
}

func TestMasterSanitizesRecord(t *testing.T) {
	j := masterJournal(t)
	hostile := func(r *errlog.Record) {
		r.Component, r.ErrID, r.Time, r.Count, r.Level = "Daemon\n", "../../x", "2099-01-01T00:00:00Z", -5, "FATAL"
		r.Stack = strings.Repeat("x", 1<<20)
		r.Version = strings.Repeat("v", 500)
		r.Msg = "login failed password=hunter2xyz"
		r.Fields = map[string]string{"stderr_tail": "TAIL", "argv": "mysql -psecret", "token": "abc", "path": "/a"}
	}
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(0, 1, hostile), masterNow)
	rs := stored(t, j)
	if len(rs) != 1 {
		t.Fatalf("stored %+v", rs)
	}
	r := rs[0]
	if r.Component != "unknown" || r.Level != errlog.LevelWarn || r.Count != 1 || len(r.Stack) > 4<<10 || len(r.Stack) < 2<<10 || len(r.Version) > 64 {
		t.Errorf("record %+v", r)
	}
	if r.ErrID != nodeErrID(nodeA, "unknown", "", r.Msg) || len(r.ErrID) != 12 {
		t.Errorf("err_id %q", r.ErrID)
	}
	if r.Time != masterNow.Format(time.RFC3339Nano) {
		t.Errorf("time %q", r.Time)
	}
	if strings.Contains(r.Msg, "hunter2") {
		t.Errorf("msg not redacted: %q", r.Msg)
	}
	if _, ok := r.Fields["stderr_tail"]; ok || r.Fields["argv"] != "" || r.Fields["token"] == "abc" || r.Fields["path"] != "/a" {
		t.Errorf("fields %v", r.Fields)
	}
}

func TestMasterCapsBatchAt200(t *testing.T) {
	j := masterJournal(t)
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(0, 5000, nil), masterNow)
	rs := stored(t, j)
	ws := dropWarnings(rs)
	if got := len(byHost(rs, "web-1")); got != 200 {
		t.Fatalf("stored %d", got)
	}
	if len(ws) != 1 || !strings.Contains(ws[0].Msg, "fleet: 4800 error records from web-1 dropped") {
		t.Fatalf("warnings %+v", ws)
	}
}

func replicaFor(t *testing.T, j *errlog.Journal, reg nodeNamer, lim *nodeLimiter, now *time.Time) *replicaSink {
	t.Helper()
	r := newReplicaSink(t.TempDir(), StoreOptions{}, nil)
	r.onErrors = func(nodeID string, d fleet.ErrorsData) error { return ingestChildErrors(j, reg, lim, nodeID, d, *now) }
	return r
}

func postLikeShipper(t *testing.T, r *replicaSink, j *errlog.Journal, node string, ds []fleet.ErrorsData, now *time.Time, wait time.Duration) int {
	t.Helper()
	var recs []fleet.Record
	for i, d := range ds {
		b, _ := json.Marshal(d)
		recs = append(recs, fleet.Record{Seq: uint64(i + 1), Kind: fleet.KindErrors, TS: now.Unix(), Data: b})
	}
	busy := 0
	for len(recs) > 0 {
		n := min(16, len(recs))
		for tries := 0; ; tries++ {
			err := r.Backfill(node, recs[:n])
			if err == nil {
				break
			}
			if !errors.Is(err, fleet.ErrBusy) || tries > 500 {
				t.Fatalf("backfill: %v after %d tries", err, tries)
			}
			busy++
			*now = now.Add(wait)
			j.Flush(5 * time.Second)
		}
		recs = recs[n:]
	}
	return busy
}

func batches(from, n, size int, mod func(*errlog.Record)) []fleet.ErrorsData {
	var out []fleet.ErrorsData
	for i := from; i < from+n; i += size {
		out = append(out, batch(i, min(size, from+n-i), mod))
	}
	return out
}

func TestMasterRateLimitsNode(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	now := masterNow
	r := replicaFor(t, j, reg, lim, &now)
	postLikeShipper(t, r, j, nodeA, batches(0, 3000, 200, nil), &now, 0)
	postLikeShipper(t, r, j, nodeB, batches(0, 200, 200, nil), &now, 0)
	rs := stored(t, j)
	if got := len(byHost(rs, "web-1")); got != 2000 {
		t.Errorf("node A stored %d", got)
	}
	if got := len(byHost(rs, "web-2")); got != 200 {
		t.Errorf("node B stored %d", got)
	}
	if ws := dropWarnings(rs); len(ws) != 1 || !strings.Contains(ws[0].Msg, "from web-1 dropped") {
		t.Fatalf("warnings %+v", ws)
	}
	now = masterNow.Add(2 * time.Minute)
	postLikeShipper(t, r, j, nodeA, batches(5000, 200, 200, nil), &now, 0)
	rs = stored(t, j)
	if ws := dropWarnings(rs); len(ws) != 2 || !strings.Contains(ws[1].Msg, "fleet: 800 error records from web-1 dropped") {
		t.Fatalf("warnings after a minute %+v", ws)
	}
	if got := len(byHost(rs, "web-1")); got != 2000+200 {
		t.Errorf("node A after refill stored %d", got)
	}
}

func TestHonestBacklogFullyStored(t *testing.T) {
	j := masterJournal(t)
	now := masterNow
	r := replicaFor(t, j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), &now)
	postLikeShipper(t, r, j, nodeA, batches(0, 2000, 200, nil), &now, 0)
	rs := stored(t, j)
	if got := len(byHost(rs, "web-1")); got != 2000 {
		t.Fatalf("stored %d of 2000", got)
	}
	if ws := dropWarnings(rs); len(ws) != 0 {
		t.Fatalf("warnings %+v", ws)
	}
}

func maxRecord(r *errlog.Record) {
	r.Msg = strings.Repeat("<m>", 700)
	r.Stack = strings.Repeat("s", 8<<10)
	r.Fields = map[string]string{}
	for i := 0; i < 30; i++ {
		r.Fields[fmt.Sprintf("f%02d", i)] = "v"
	}
	r.Fields["big"] = strings.Repeat("v", 5000)
}

func TestMasterCutsRecordTo8KiB(t *testing.T) {
	j := masterJournal(t)
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(1, 1, maxRecord), masterNow)
	rs := byHost(stored(t, j), "web-1")
	if len(rs) != 1 {
		t.Fatalf("stored %d", len(rs))
	}
	b, _ := json.Marshal(rs[0])
	if len(b) > 8<<10 || rs[0].Fields["node_id"] != nodeA || rs[0].Fields["origin_err_id"] != fmt.Sprintf("%012x", 1) || rs[0].Msg == "" {
		t.Fatalf("record of %d bytes: %.300s", len(b), b)
	}
	if w := wireRecord(localRec(1, maxRecord)); len(w) == 0 || len(w) > 8<<10 {
		t.Fatalf("child cut %d", len(w))
	}
}

func TestChildBurstCannotRotateMasterRecords(t *testing.T) {
	j := masterJournal(t)
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: "0123456789ab", Msg: "master own"})
	j.Flush(5 * time.Second)
	now := masterNow
	r := replicaFor(t, j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), &now)
	postLikeShipper(t, r, j, nodeA, batches(0, 2000, 200, maxRecord), &now, time.Minute)
	j.Flush(5 * time.Second)
	if _, ok, err := errlog.Get(j.Dir(), "0123456789ab"); !ok || err != nil {
		t.Fatalf("master's own record gone: %v", err)
	}
	elapsed := now.Sub(masterNow)
	var total int
	for _, rec := range byHost(stored(t, j), "web-1") {
		b, _ := json.Marshal(rec)
		total += len(b)
	}
	if limit := (1 << 20) + int(elapsed.Minutes()*float64(256<<10)) + 8<<10; total > limit {
		t.Fatalf("stored %d bytes in %v, limit %d", total, elapsed, limit)
	}
}

func TestOriginErrIDKeptAcrossNodes(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	same := func(r *errlog.Record) {
		r.ErrID, r.Msg = "abcdefabcdef", "disk full"
		r.Fields = map[string]string{"origin_err_id": "ffffffffffff"}
	}
	ingestChildErrors(j, reg, lim, nodeA, batch(1, 1, same), masterNow)
	ingestChildErrors(j, reg, lim, nodeB, batch(1, 1, same), masterNow)
	bad := func(r *errlog.Record) { r.ErrID = "zz" }
	ingestChildErrors(j, reg, lim, nodeB, batch(9, 1, bad), masterNow)
	j.Flush(5 * time.Second)
	gs, err := daemonErrorsAPI(j).Groups(core.ErrorQuery{Component: "collector"})
	if err != nil || len(gs) != 3 {
		t.Fatalf("groups %+v %v", gs, err)
	}
	origins := map[string]int{}
	for _, g := range gs {
		d, err := daemonErrorsAPI(j).Get(g.ErrID)
		if err != nil {
			t.Fatal(err)
		}
		origins[d.Latest.Fields["origin_err_id"]]++
		if p := errlog.ForPlugin(d.Latest); p.Fields["origin_err_id"] != d.Latest.Fields["origin_err_id"] {
			t.Errorf("plugin view lost origin_err_id: %v", p.Fields)
		}
	}
	if origins["abcdefabcdef"] != 2 || origins[""] != 1 || origins["ffffffffffff"] != 0 {
		t.Fatalf("origins %v", origins)
	}
}

func TestMasterTimeAndComponentLimits(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1"}
	future := func(id, count int) json.RawMessage {
		return childRec(id, func(r *errlog.Record) {
			r.ErrID, r.Time, r.Count = "aaaaaaaaaaaa", masterNow.Add(time.Hour+time.Duration(count)*time.Second).Format(time.RFC3339Nano), count
		})
	}
	ingestChildErrors(j, reg, lim, nodeA, fleet.ErrorsData{Records: []json.RawMessage{future(1, 1), future(2, 7)}}, masterNow)
	old := func(r *errlog.Record) { r.ErrID, r.Time = "bbbbbbbbbbbb", "2001-01-01T00:00:00Z" }
	ingestChildErrors(j, reg, lim, nodeA, batch(3, 1, old), masterNow)
	comps := func(i int) func(*errlog.Record) {
		return func(r *errlog.Record) { r.Component = fmt.Sprintf("c%03d", i) }
	}
	var d fleet.ErrorsData
	for i := 0; i < 80; i++ {
		d.Records = append(d.Records, childRec(100+i, comps(i)))
	}
	ingestChildErrors(j, reg, lim, nodeA, d, masterNow)
	count, seen := 0, map[string]bool{}
	for _, r := range byHost(stored(t, j), "web-1") {
		if r.Fields["origin_err_id"] == "aaaaaaaaaaaa" {
			count += r.Count
		}
		if r.Fields["origin_err_id"] == "bbbbbbbbbbbb" {
			if tm, _ := time.Parse(time.RFC3339Nano, r.Time); tm.Before(masterNow.Add(-8 * 24 * time.Hour)) {
				t.Errorf("backdated time kept: %s", r.Time)
			}
		}
		seen[r.Component] = true
	}
	if count != 8 {
		t.Errorf("folded count %d", count)
	}
	if len(seen) > 64+1 || !seen["unknown"] {
		t.Errorf("%d components", len(seen))
	}
}

func TestChildFieldKeysRestricted(t *testing.T) {
	j := masterJournal(t)
	odd := func(r *errlog.Record) {
		r.Fields = map[string]string{"nоde_id": "x", "ghp_abcdefghijklmnopqrstuvwxyz0123456789": "v", "password": "p", "ok.key-1_x": "fine"}
	}
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(1, 1, odd), masterNow)
	rs := byHost(stored(t, j), "web-1")
	if len(rs) != 1 {
		t.Fatalf("stored %+v", rs)
	}
	f := rs[0].Fields
	if len(f) != 4 || f["ok.key-1_x"] != "fine" || f["password"] != "[redacted]" || f["node_id"] != nodeA || f["origin_err_id"] == "" {
		t.Fatalf("fields %v", f)
	}
	if w := string(wireRecord(localRec(1, odd))); strings.Contains(w, "ghp_") || strings.Contains(w, "о") {
		t.Fatalf("child sent %s", w)
	}
}

func TestNodeReportedDropsWordedApart(t *testing.T) {
	j := masterJournal(t)
	d := batch(1, 1, nil)
	d.Dropped = 42
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, d, masterNow)
	ws := dropWarnings(stored(t, j))
	if len(ws) != 1 || ws[0].Msg != "fleet: web-1 reports 42 error records dropped on the node" {
		t.Fatalf("warnings %+v", ws)
	}
}

func TestResentBatchIsDropped(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1"}
	d := batch(0, 50, nil)
	ingestChildErrors(j, reg, lim, nodeA, d, masterNow)
	ingestChildErrors(j, reg, lim, nodeA, d, masterNow.Add(time.Second))
	rs := stored(t, j)
	if got := len(byHost(rs, "web-1")); got != 50 {
		t.Fatalf("stored %d", got)
	}
	if len(dropWarnings(rs)) != 0 {
		t.Fatalf("a re-send is not a refusal: %+v", rs)
	}
}

func TestFoldRecordAfterOtherErrorIsKept(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1"}
	at := func(id, sec int, count int) json.RawMessage {
		return childRec(id, func(r *errlog.Record) {
			r.Time = masterNow.Add(-time.Hour + time.Duration(sec)*time.Second).Format(time.RFC3339Nano)
			r.Count = count
		})
	}
	ingestChildErrors(j, reg, lim, nodeA, fleet.ErrorsData{Records: []json.RawMessage{at(1, 0, 1), at(2, 40, 1)}}, masterNow)
	ingestChildErrors(j, reg, lim, nodeA, fleet.ErrorsData{Records: []json.RawMessage{at(1, 30, 7)}}, masterNow.Add(time.Minute))
	n := 0
	for _, r := range byHost(stored(t, j), "web-1") {
		if r.ErrID == nodeErrID(nodeA, "collector", fmt.Sprintf("%012x", 1), "") {
			n += r.Count
		}
	}
	if n != 8 {
		t.Fatalf("count of the folded group = %d", n)
	}
}

func TestMasterSkipsMalformedRecords(t *testing.T) {
	j := masterJournal(t)
	d := fleet.ErrorsData{Records: []json.RawMessage{json.RawMessage(`"x"`), json.RawMessage(`[1]`), childRec(1, nil)}}
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, d, masterNow)
	if got := len(byHost(stored(t, j), "web-1")); got != 1 {
		t.Fatalf("stored %d", got)
	}
}

func TestChildRecordsFilteredForPlugins(t *testing.T) {
	old := daemonJournal
	t.Cleanup(func() { daemonJournal = old })
	daemonJournal = masterJournal(t)
	tails := func(r *errlog.Record) {
		r.Fields = map[string]string{"stderr_tail": "TAIL-ERR", "command": "CMD-LINE", "exit": "1"}
	}
	ingestChildErrors(daemonJournal, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(1, 1, tails), masterNow)
	daemonJournal.Flush(5 * time.Second)
	id := nodeErrID(nodeA, "collector", fmt.Sprintf("%012x", 1), "")
	if d, err := daemonErrorsAPI(daemonJournal).Get(id); err != nil || d.Latest.Fields["command"] != "CMD-LINE" {
		t.Fatalf("admin detail %+v %v", d, err)
	}

	m := manifest.Manifest{ID: "issues", Version: "1.0.0", HostAPI: "^1.4", Permissions: []manifest.Permission{manifest.PermErrorsRead}}
	inv := newHostTestInventory(plugin.Installed{ID: "issues", Version: "1.0.0", State: plugin.StateEnabled, Granted: m.Permissions, Manifest: m})
	reg := pluginhost.NewRegistrar(control.NewTokens())
	if _, err := reg.Register("issues", m.Permissions, false); err != nil {
		t.Fatal(err)
	}
	h := pluginhost.NewHost(pluginhost.HostDeps{Inventory: func() plugin.Inventory { return inv }, Registrar: reg, Errors: daemonErrorJournal{}})
	if _, err := h.Hello("issues", protocol.HelloRequest{HostAPI: m.HostAPI, PluginVersion: m.Version, PluginID: m.ID}); err != nil {
		t.Fatal(err)
	}
	d, err := h.Error("issues", protocol.ErrorRequest{ErrID: id})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "TAIL-") || strings.Contains(string(b), "CMD-LINE") || !strings.Contains(string(b), "web-1") {
		t.Fatalf("plugin view %s", b)
	}
}

func TestErrorsPageHostFilterOnMaster(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("master-1")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", Msg: "local trouble"})
	ingestChildErrors(j, reg, lim, nodeA, batch(0, 3, nil), masterNow)
	ingestChildErrors(j, reg, lim, nodeB, batch(10, 2, nil), masterNow)
	j.Flush(5 * time.Second)
	gs, err := errlog.Groups(j.Dir(), errlog.Query{Host: "web-1"})
	if err != nil || len(gs) != 3 {
		t.Fatalf("groups %+v %v", gs, err)
	}
	for _, g := range gs {
		if len(g.Hosts) != 1 || g.Hosts[0] != "web-1" {
			t.Errorf("group %+v", g)
		}
	}
	if gs, _ := errlog.Groups(j.Dir(), errlog.Query{Host: "master-1"}); len(gs) != 1 || gs[0].Msg != "local trouble" {
		t.Errorf("master groups %+v", gs)
	}
}

type sentBatch struct {
	ts int64
	d  fleet.ErrorsData
}

func testShipper(host string) (*errorShipper, *[]sentBatch) {
	var sent []sentBatch
	s := newErrorShipper(host, func(ts int64, d fleet.ErrorsData) { sent = append(sent, sentBatch{ts, d}) }, func() time.Time { return masterNow })
	return s, &sent
}

func localRec(i int, mod func(*errlog.Record)) errlog.Record {
	var r errlog.Record
	_ = json.Unmarshal(childRec(i, mod), &r)
	r.Host = "child-1"
	return r
}

func TestChildBatchesOncePerMinute(t *testing.T) {
	ob, err := fleet.OpenOutbox(t.TempDir(), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	log, _ := errlogtest.New(t)
	tee := newOutboxTee(ob, log)
	errs, err := fleet.OpenOutbox(t.TempDir(), 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer errs.Close()
	tee.errs = errs
	s := newErrorShipper("child-1", tee.Errors, func() time.Time { return masterNow })
	for i := 0; i < 500; i++ {
		s.add(localRec(i, nil))
	}
	if recs, _ := errs.Read(0, 1<<20, 10); len(recs) != 0 {
		t.Fatalf("shipped before the minute: %d", len(recs))
	}
	s.ship()
	s.ship()
	recs, err := errs.Read(0, 1<<20, 10)
	if err != nil || len(recs) != 1 || recs[0].Kind != fleet.KindErrors {
		t.Fatalf("outbox %+v %v", recs, err)
	}
	var d fleet.ErrorsData
	if err := json.Unmarshal(recs[0].Data, &d); err != nil || len(d.Records) != 200 || d.Dropped != 300 {
		t.Fatalf("batch %d records dropped %d %v", len(d.Records), d.Dropped, err)
	}
	var first errlog.Record
	_ = json.Unmarshal(d.Records[0], &first)
	if first.ErrID != fmt.Sprintf("%012x", 300) {
		t.Fatalf("oldest kept %+v", first)
	}
	s.add(localRec(900, nil))
	s.ship()
	recs, _ = errs.Read(0, 1<<20, 10)
	d = fleet.ErrorsData{}
	if len(recs) != 2 || json.Unmarshal(recs[1].Data, &d) != nil || len(d.Records) != 1 || d.Dropped != 0 {
		t.Fatalf("second batch %+v", recs)
	}
}

func TestChildBatchUnder128KiB(t *testing.T) {
	s, sent := testShipper("child-1")
	big := func(r *errlog.Record) {
		r.Stack = strings.Repeat("goroutine 1 [running]:\nmain.f()\n\t/src/x.go:12\n", 400)[:errlog.MaxStack]
		r.Fields = map[string]string{"stderr_tail": "TAIL", "stdout_tail": "TAIL", "argv": "ls -la", "big": strings.Repeat("y", 4000), "big2": strings.Repeat("z", 4000), "small": "ok"}
	}
	for i := 0; i < 200; i++ {
		s.add(localRec(i, big))
	}
	total := 0
	for len(*sent) == 0 || len((*sent)[len(*sent)-1].d.Records) > 0 {
		before := len(*sent)
		s.ship()
		if len(*sent) == before {
			break
		}
		last := (*sent)[len(*sent)-1]
		b, _ := json.Marshal(last.d)
		if len(b) > 128<<10 {
			t.Fatalf("batch of %d bytes", len(b))
		}
		for _, raw := range last.d.Records {
			if len(raw) > 8<<10 || strings.Contains(string(raw), "TAIL") || strings.Contains(string(raw), "argv") {
				t.Fatalf("entry of %d bytes: %.200s", len(raw), raw)
			}
			var r errlog.Record
			_ = json.Unmarshal(raw, &r)
			if len(r.Stack) > 4<<10 || r.Fields["small"] != "ok" {
				t.Fatalf("entry %+v", r.Fields)
			}
		}
		total += len(last.d.Records)
	}
	if total != 200 || len(*sent) < 2 {
		t.Fatalf("shipped %d records in %d batches", total, len(*sent))
	}
}

func TestChildRedactsBeforeSending(t *testing.T) {
	s, sent := testShipper("child-1")
	s.add(localRec(1, func(r *errlog.Record) {
		r.Msg = "connect postgres://app:Sup3rS3cret@db/x failed"
		r.Fields = map[string]string{"password": "hunter2hunter2", "url": "https://u:Pa55word9@h/"}
	}))
	s.ship()
	if len(*sent) != 1 {
		t.Fatal("nothing sent")
	}
	b := string((*sent)[0].d.Records[0])
	if strings.Contains(b, "Sup3rS3cret") || strings.Contains(b, "hunter2") || strings.Contains(b, "Pa55word9") {
		t.Fatalf("secret on the wire: %s", b)
	}
}

func TestChildSkipsForeignHost(t *testing.T) {
	s, sent := testShipper("child-1")
	r := localRec(1, nil)
	r.Host = "web-9"
	s.add(r)
	s.ship()
	if len(*sent) != 0 {
		t.Fatalf("sent %+v", *sent)
	}
}

func TestChildIdleAppendsNothing(t *testing.T) {
	s, sent := testShipper("child-1")
	s.ship()
	s.ship()
	if len(*sent) != 0 {
		t.Fatalf("sent %+v", *sent)
	}
}

func TestFleetErrorsOnWriteReachesShipper(t *testing.T) {
	s, sent := testShipper("child-1")
	setChildErrorShipper(s)
	t.Cleanup(func() { setChildErrorShipper(nil) })
	fleetErrorsOnWrite(localRec(1, nil))
	setChildErrorShipper(nil)
	fleetErrorsOnWrite(localRec(2, nil))
	s.ship()
	if len(*sent) != 1 || len((*sent)[0].d.Records) != 1 {
		t.Fatalf("sent %+v", *sent)
	}
}

func TestChildCannotUseMasterErrID(t *testing.T) {
	j := masterJournal(t)
	const id = "0123456789ab"
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: id, Msg: "local trouble"})
	j.Flush(5 * time.Second)
	forge := func(r *errlog.Record) {
		r.ErrID, r.Component, r.Msg, r.Host = id, "daemon", "forged trouble", "master-1"
	}
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("master-1"), nodeA, batch(1, 1, forge), masterNow.Add(time.Hour))
	j.Flush(5 * time.Second)
	d, ok, err := errlog.Get(j.Dir(), id)
	if err != nil || !ok || d.Msg != "local trouble" || d.Count != 1 || len(d.Hosts) != 1 || d.Hosts[0] != "master-1" {
		t.Fatalf("master group touched: %+v %v %v", d, ok, err)
	}
	rs := byHost(stored(t, j), "web-1")
	if len(rs) != 1 || rs[0].ErrID == id || rs[0].ErrID != nodeErrID(nodeA, "daemon", id, "") {
		t.Fatalf("child record %+v", rs)
	}
}

func TestChildDaemonComponentStaysUnderNodeHost(t *testing.T) {
	j := masterJournal(t)
	daemon := func(r *errlog.Record) { r.Component, r.Host = "daemon", "master-1" }
	ingestChildErrors(j, fakeNamer{nodeA: "web-1"}, newNodeLimiter("master-1"), nodeA, batch(1, 1, daemon), masterNow)
	j.Flush(5 * time.Second)
	if gs, _ := errlog.Groups(j.Dir(), errlog.Query{Host: "master-1"}); len(gs) != 0 {
		t.Fatalf("child record shown as the master's: %+v", gs)
	}
	gs, _ := errlog.Groups(j.Dir(), errlog.Query{Component: "daemon"})
	if len(gs) != 1 || gs[0].Component != "daemon" || len(gs[0].Hosts) != 1 || gs[0].Hosts[0] != "web-1" {
		t.Fatalf("groups %+v", gs)
	}
}

func TestSameIDFromTwoNodesDoesNotCollide(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("master-1")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	ingestChildErrors(j, reg, lim, nodeA, batch(1, 1, nil), masterNow)
	ingestChildErrors(j, reg, lim, nodeB, batch(1, 1, nil), masterNow)
	j.Flush(5 * time.Second)
	gs, err := errlog.Groups(j.Dir(), errlog.Query{})
	if err != nil || len(gs) != 2 || gs[0].ErrID == gs[1].ErrID {
		t.Fatalf("groups %+v %v", gs, err)
	}
	for _, g := range gs {
		if len(g.Hosts) != 1 {
			t.Errorf("group spans nodes: %+v", g)
		}
	}
}

func TestErrorRecordsStayOutOfMainOutbox(t *testing.T) {
	ob, err := fleet.OpenOutbox(t.TempDir(), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	errs, err := fleet.OpenOutbox(t.TempDir(), 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer errs.Close()
	log, _ := errlogtest.New(t)
	tee := newOutboxTee(ob, log)
	tee.Samples(100, MetricSet{"cpu": 1})
	tee.Errors(101, batch(1, 3, nil))
	tee.Alert(AlertEvent{Time: 102, Key: "cpu"})
	tee.errs = errs
	tee.Errors(103, batch(4, 3, nil))
	tee.Samples(104, MetricSet{"cpu": 2})
	old := map[string]bool{fleet.KindSamples: true, fleet.KindDownEvent: true, fleet.KindAlert: true}
	recs, err := ob.Read(0, 1<<20, 100)
	if err != nil || len(recs) != 3 {
		t.Fatalf("main outbox %+v %v", recs, err)
	}
	for _, r := range recs {
		if !old[r.Kind] {
			t.Fatalf("an old binary cannot read kind %q in the main outbox", r.Kind)
		}
	}
	if er, _ := errs.Read(0, 1<<20, 100); len(er) != 1 || er[0].Kind != fleet.KindErrors {
		t.Fatalf("errors outbox %+v", er)
	}
}

func TestErrorsAPIGroupsPerNodeAndError(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("master-1")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	same := func(r *errlog.Record) { r.ErrID, r.Msg = "abcdefabcdef", "disk full" }
	ingestChildErrors(j, reg, lim, nodeA, batch(1, 1, same), masterNow)
	ingestChildErrors(j, reg, lim, nodeA, batch(2, 1, same), masterNow)
	ingestChildErrors(j, reg, lim, nodeB, batch(1, 1, same), masterNow)
	j.Flush(5 * time.Second)
	gs, err := daemonErrorsAPI(j).Groups(core.ErrorQuery{})
	if err != nil || len(gs) != 2 {
		t.Fatalf("groups %+v %v", gs, err)
	}
	hosts := map[string]int{}
	for _, g := range gs {
		if len(g.Hosts) != 1 || g.Msg != "disk full" {
			t.Fatalf("group %+v", g)
		}
		hosts[g.Hosts[0]] = g.Count
	}
	if hosts["web-1"] != 2 || hosts["web-2"] != 1 {
		t.Fatalf("groups by host %v", hosts)
	}
}

func TestErrorsSpoolFailuresCountedApart(t *testing.T) {
	ob, _ := fleet.OpenOutbox(t.TempDir(), 64<<20)
	defer ob.Close()
	dir := t.TempDir()
	errs, _ := fleet.OpenOutboxSegmented(dir, 1<<20, 64)
	errs.Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	log, lines := errlogtest.New(t)
	tee := newOutboxTee(ob, log)
	tee.errs = errs
	tee.Errors(1, batch(1, 1, nil))
	tee.Errors(2, batch(2, 1, nil))
	if tee.Failures() != 0 || tee.ErrorFailures() != 2 {
		t.Fatalf("failures %d errors %d", tee.Failures(), tee.ErrorFailures())
	}
	ls := lines()
	if len(ls) != 1 || !strings.Contains(ls[0].Msg, "fleet: errors outbox append failed (1 so far)") {
		t.Fatalf("log %+v", ls)
	}
}

func TestFleetBudgetProtectsMasterRecords(t *testing.T) {
	j := masterJournal(t)
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: "0123456789ab", Msg: "master own"})
	j.Flush(5 * time.Second)
	lim := newNodeLimiter("master-1")
	reg := fakeNamer{}
	var nodes []string
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("%032x", i+1)
		reg[id] = fmt.Sprintf("web-%d", i)
		nodes = append(nodes, id)
	}
	busy := 0
	for _, id := range nodes {
		for _, d := range batches(0, 128, 16, maxRecord) {
			if err := ingestChildErrors(j, reg, lim, id, d, masterNow); errors.Is(err, fleet.ErrBusy) {
				busy++
			}
		}
		j.Flush(5 * time.Second)
	}
	if _, ok, _ := errlog.Get(j.Dir(), "0123456789ab"); !ok {
		t.Fatal("master's own record rotated out")
	}
	total := 0
	for _, rec := range stored(t, j) {
		if rec.Fields["node_id"] != "" {
			b, _ := json.Marshal(rec)
			total += len(b)
		}
	}
	if total > 2<<20 || busy == 0 {
		t.Fatalf("stored %d bytes, %d busy", total, busy)
	}
	last := nodes[len(nodes)-1]
	if err := ingestChildErrors(j, reg, lim, last, batch(0, 16, maxRecord), masterNow); !errors.Is(err, fleet.ErrBusy) {
		t.Fatalf("over the fleet budget: %v", err)
	}
	if err := ingestChildErrors(j, reg, lim, last, batch(0, 16, maxRecord), masterNow.Add(time.Minute)); err != nil {
		t.Fatalf("after a minute: %v", err)
	}
}

func TestPluginErrorLookupSeesAgentNodes(t *testing.T) {
	old := daemonJournal
	t.Cleanup(func() { daemonJournal = old })
	daemonJournal = masterJournal(t)
	daemonJournal.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", Msg: "local trouble"})
	if err := ingestChildErrors(daemonJournal, fakeNamer{nodeA: "web-1"}, newNodeLimiter("m"), nodeA, batch(1, 1, nil), masterNow); err != nil {
		t.Fatal(err)
	}
	daemonJournal.Flush(5 * time.Second)

	m := manifest.Manifest{ID: "issues", Version: "1.0.0", HostAPI: "^1.4", Permissions: []manifest.Permission{manifest.PermErrorsRead}}
	inv := newHostTestInventory(plugin.Installed{ID: "issues", Version: "1.0.0", State: plugin.StateEnabled, Granted: m.Permissions, Manifest: m})
	reg := pluginhost.NewRegistrar(control.NewTokens())
	if _, err := reg.Register("issues", m.Permissions, false); err != nil {
		t.Fatal(err)
	}
	h := pluginhost.NewHost(pluginhost.HostDeps{Inventory: func() plugin.Inventory { return inv }, Registrar: reg, Errors: daemonErrorJournal{}})
	if _, err := h.Hello("issues", protocol.HelloRequest{HostAPI: m.HostAPI, PluginVersion: m.Version, PluginID: m.ID}); err != nil {
		t.Fatal(err)
	}
	resp, err := h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var agent, local bool
	for _, g := range resp.Groups {
		agent = agent || slices.Contains(g.Hosts, "web-1")
		local = local || g.Message == "local trouble"
	}
	if !agent || !local {
		t.Fatalf("errors lookup lacks a web-1 group or the master's own group: %+v", resp.Groups)
	}
	d, err := h.Error("issues", protocol.ErrorRequest{ErrID: nodeErrID(nodeA, "collector", fmt.Sprintf("%012x", 1), "")})
	if err != nil {
		t.Fatalf("agent error not found by its master id: %v", err)
	}
	if b, _ := json.Marshal(d); !strings.Contains(string(b), "web-1") {
		t.Fatalf("detail lacks the agent host: %s", b)
	}
}
