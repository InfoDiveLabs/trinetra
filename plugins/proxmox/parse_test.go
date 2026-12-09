package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func dataOf(t testing.TB, b []byte) []byte {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	return env.Data
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestParseGuests(t *testing.T) {
	gs, err := parseGuests(dataOf(t, fixture(t, "pve_resources_vm.json")))
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 4 {
		t.Fatalf("got %d guests, want 4 (template dropped): %+v", len(gs), gs)
	}
	g := gs[0]
	if g.VMID != "100" || g.Name != "web01" || g.Type != "qemu" || g.Node != "pve1" || g.Status != "running" {
		t.Fatalf("guest = %+v", g)
	}
	if !near(g.CPUPct, 4.12) || !near(g.MemPct, 50) || g.Uptime != 864321 {
		t.Fatalf("metrics = %+v", g)
	}
	if gs[2].Type != "lxc" || gs[2].VMID != "200" {
		t.Fatalf("lxc guest = %+v", gs[2])
	}
	if gs[3].Status != "stopped" || gs[3].MemPct != 0 {
		t.Fatalf("stopped guest = %+v", gs[3])
	}
}

func TestParseGuestsTolerant(t *testing.T) {
	gs, err := parseGuests([]byte(`[{"type":"qemu","vmid":"7","name":"s","node":"n","status":"running","cpu":"0.5","maxmem":0,"mem":10},
		{"type":"qemu"},{"type":"sdn","id":"sdn/x"},{"type":"lxc","vmid":8,"node":"n","status":"stopped"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 2 || gs[0].VMID != "7" || !near(gs[0].CPUPct, 50) || gs[0].MemPct != 0 {
		t.Fatalf("guests = %+v", gs)
	}
	if gs[1].Name != "" {
		t.Fatalf("unnamed guest = %+v", gs[1])
	}
}

func TestParseNodes(t *testing.T) {
	ns, err := parseNodes(dataOf(t, fixture(t, "pve_nodes.json")))
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 2 || ns[0].Name != "pve1" || !ns[0].Online || !near(ns[0].CPUPct, 8.73) || !near(ns[0].MemPct, 30.4) {
		t.Fatalf("nodes = %+v", ns)
	}
	off, err := parseNodes([]byte(`[{"node":"pve3","status":"offline","type":"node","id":"node/pve3"}]`))
	if err != nil || len(off) != 1 || off[0].Online || off[0].CPUPct != 0 {
		t.Fatalf("offline = %+v, %v", off, err)
	}
}

func TestParseStorages(t *testing.T) {
	ss, err := parseStorages(dataOf(t, fixture(t, "pve_resources_storage.json")))
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 4 {
		t.Fatalf("shared storage not deduplicated: %+v", ss)
	}
	var nfs Storage
	for _, s := range ss {
		if s.ID == "nfs-media" {
			nfs = s
		}
	}
	if !nfs.Shared || nfs.Node != "pve1" || !near(nfs.UsedPct, 87.89) || !nfs.Active {
		t.Fatalf("nfs = %+v", nfs)
	}
	un, _ := parseStorages([]byte(`[{"type":"storage","storage":"gone","node":"n","status":"unknown","shared":0,"disk":0,"maxdisk":0}]`))
	if len(un) != 1 || un[0].Active || un[0].UsedPct != 0 {
		t.Fatalf("unavailable storage = %+v", un)
	}
}

func TestParsersSurviveEmptyAndGarbage(t *testing.T) {
	parsers := map[string]func([]byte) (int, error){
		"guests":     func(b []byte) (int, error) { v, err := parseGuests(b); return len(v), err },
		"nodes":      func(b []byte) (int, error) { v, err := parseNodes(b); return len(v), err },
		"storage":    func(b []byte) (int, error) { v, err := parseStorages(b); return len(v), err },
		"datastores": func(b []byte) (int, error) { v, err := parseDatastores(b); return len(v), err },
		"snapshots":  func(b []byte) (int, error) { v, err := parseSnapshots("s", "", b); return len(v), err },
		"tasks":      func(b []byte) (int, error) { v, err := parseTasks(b); return len(v), err },
	}
	for name, p := range parsers {
		for _, in := range []string{"", "   ", "\x00\xff\xfe", "{", `{"a":1}`, `"str"`, `[1,2,3]`, `[{"vmid":{}}]`, "null", "[]"} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s(%q) panicked: %v", name, in, r)
					}
				}()
				n, err := p([]byte(in))
				if err == nil && n != 0 {
					t.Errorf("%s(%q) = %d items without error", name, in, n)
				}
			}()
		}
	}
}

func TestParseDatastores(t *testing.T) {
	ds, err := parseDatastores(dataOf(t, fixture(t, "pbs_datastore_usage.json")))
	if err != nil || len(ds) != 2 {
		t.Fatalf("datastores = %+v, %v", ds, err)
	}
	if ds[0].Name != "main" || !near(ds[0].UsedPct, 37.5) || !near(ds[1].UsedPct, 95.0) {
		t.Fatalf("datastores = %+v", ds)
	}
}

func TestParseSnapshots(t *testing.T) {
	ss, err := parseSnapshots("main", "", dataOf(t, fixture(t, "pbs_snapshots_main.json")))
	if err != nil || len(ss) != 5 {
		t.Fatalf("snapshots = %+v, %v", ss, err)
	}
	s := ss[0]
	if s.Store != "main" || s.Type != "vm" || s.ID != "100" || s.Time != 1733629200 || s.Comment != "web01" || s.Verify != "ok" {
		t.Fatalf("snapshot = %+v", s)
	}
	if ss[3].Verify != "" {
		t.Fatalf("unverified snapshot = %+v", ss[3])
	}
}

func TestParseTasks(t *testing.T) {
	ts, err := parseTasks(dataOf(t, fixture(t, "pbs_tasks_errors.json")))
	if err != nil || len(ts) != 2 {
		t.Fatalf("tasks = %+v, %v", ts, err)
	}
	if ts[0].Store != "main" || ts[0].Type != "vm" || ts[0].ID != "101" || ts[0].Start != 1733599232 || !strings.Contains(ts[0].Status, "errors") {
		t.Fatalf("task = %+v", ts[0])
	}
	if ts[1].Store != "offsite" || ts[1].Type != "ct" || ts[1].ID != "200" {
		t.Fatalf("task = %+v", ts[1])
	}
	odd, err := parseTasks([]byte(`[{"worker_type":"backup","worker_id":"weird","starttime":5,"status":"OK"},
		{"worker_type":"backup","worker_id":"s\\x3avm\\x2f9","starttime":6,"status":"WARNINGS: 1"},{"worker_type":"gc","worker_id":"s","status":"boom"}]`))
	if err != nil || len(odd) != 2 || odd[0].Store != "weird" || odd[0].ID != "" || odd[1].Store != "s" || odd[1].ID != "9" {
		t.Fatalf("odd tasks = %+v, %v", odd, err)
	}
	if odd[0].Failed() || odd[1].Failed() {
		t.Fatalf("OK and WARNINGS must not count as failed: %+v", odd)
	}
	if !ts[0].Failed() {
		t.Fatal("error status must count as failed")
	}
}

func TestFetchPVE(t *testing.T) {
	f := newFakePVE(t)
	c := mustClient(t, f.URL, pveAuth, false, "", 2*time.Second)
	d := fetchPVE(context.Background(), c)
	if d.GuestsErr != nil || d.NodesErr != nil || d.StorageErr != nil {
		t.Fatalf("errors: %v %v %v", d.GuestsErr, d.NodesErr, d.StorageErr)
	}
	if len(d.Guests) != 4 || len(d.Nodes) != 2 || len(d.Storage) != 4 {
		t.Fatalf("data = %d guests, %d nodes, %d storage", len(d.Guests), len(d.Nodes), len(d.Storage))
	}
	f.set("nodes", []byte(`{"data":"nonsense"}`))
	d = fetchPVE(context.Background(), c)
	if d.NodesErr == nil || d.GuestsErr != nil || len(d.Guests) != 4 {
		t.Fatalf("a bad nodes response must not discard guests: %+v", d)
	}
}

func TestFetchPBSPaginatesTasks(t *testing.T) {
	f := newFakePBS(t)
	var many []json.RawMessage
	for i := 0; i < 230; i++ {
		many = append(many, json.RawMessage(fmt.Sprintf(`{"worker_type":"backup","worker_id":"main:vm/%d","starttime":%d,"status":"error %d"}`, 1000+i, fixedNow-100-i, i)))
	}
	f.setTasks(many)
	c := mustClient(t, f.URL, pbsAuth, false, "", 2*time.Second)
	d := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if d.DSErr != nil || d.SnapErr != nil || d.TaskErr != nil {
		t.Fatalf("errors: %v %v %v", d.DSErr, d.SnapErr, d.TaskErr)
	}
	if len(d.Tasks) != 230 {
		t.Fatalf("got %d tasks, want 230 across pages", len(d.Tasks))
	}
	if len(d.Datastores) != 2 || len(d.Snaps) != 7 {
		t.Fatalf("datastores %d, snapshots %d", len(d.Datastores), len(d.Snaps))
	}
	f.mu.Lock()
	var sawFilter bool
	for _, r := range f.reqs {
		if strings.Contains(r, "typefilter=backup") && strings.Contains(r, "errors=1") && strings.Contains(r, "since=") {
			sawFilter = true
		}
	}
	f.mu.Unlock()
	if !sawFilter {
		t.Fatalf("task query lacks typefilter/errors/since: %v", f.reqs)
	}
}

func TestFetchPBSTaskPageCap(t *testing.T) {
	f := newFakePBS(t)
	var many []json.RawMessage
	for i := 0; i < 3000; i++ {
		many = append(many, json.RawMessage(fmt.Sprintf(`{"worker_type":"backup","worker_id":"main:vm/%d","starttime":%d,"status":"error"}`, i, fixedNow-100)))
	}
	f.setTasks(many)
	c := mustClient(t, f.URL, pbsAuth, false, "", 5*time.Second)
	d := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if len(d.Tasks) > maxTaskPages*taskPageSize {
		t.Fatalf("fetched %d tasks, cap is %d", len(d.Tasks), maxTaskPages*taskPageSize)
	}
}

func TestFetchPBSPartialFailures(t *testing.T) {
	f := newFakePBS(t)
	f.mu.Lock()
	delete(f.snaps, "offsite")
	f.mu.Unlock()
	c := mustClient(t, f.URL, pbsAuth, false, "", 2*time.Second)
	d := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if d.SnapErr == nil || !strings.Contains(d.SnapErr.Error(), "offsite") {
		t.Fatalf("SnapErr = %v", d.SnapErr)
	}
	if d.DSErr != nil || d.TaskErr != nil || len(d.Datastores) != 2 {
		t.Fatalf("other parts must survive: %+v", d)
	}
}
