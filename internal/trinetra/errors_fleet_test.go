package trinetra

import (
	"encoding/json"
	"fmt"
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
	if r.Component != "unknown" || r.Level != errlog.LevelWarn || r.Count != 1 || len(r.Stack) != errlog.MaxStack || len(r.Version) > 64 {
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

func TestMasterRateLimitsNode(t *testing.T) {
	j := masterJournal(t)
	lim := newNodeLimiter("m")
	reg := fakeNamer{nodeA: "web-1", nodeB: "web-2"}
	for i := 0; i < 3000; i += 200 {
		ingestChildErrors(j, reg, lim, nodeA, batch(i, 200, nil), masterNow)
		j.Flush(5 * time.Second)
	}
	ingestChildErrors(j, reg, lim, nodeB, batch(0, 200, nil), masterNow)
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
	ingestChildErrors(j, reg, lim, nodeA, batch(5000, 200, nil), masterNow.Add(2*time.Minute))
	rs = stored(t, j)
	if ws := dropWarnings(rs); len(ws) != 2 || !strings.Contains(ws[1].Msg, "fleet: 800 error records from web-1 dropped") {
		t.Fatalf("warnings after a minute %+v", ws)
	}
	if got := len(byHost(rs, "web-1")); got != 2000+200 {
		t.Errorf("node A after refill stored %d", got)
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
