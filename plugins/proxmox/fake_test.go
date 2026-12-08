package main

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fixedNow  = 1733640000
	pveAuth   = "PVEAPIToken=root@pam!trinetra=s3cret"
	pbsAuth   = "PBSAPIToken=backup@pbs!trinetra:s3cret"
	pveTokID  = "root@pam!trinetra"
	pbsTokID  = "backup@pbs!trinetra"
	tokSecret = "s3cret"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixedClock() time.Time { return time.Unix(fixedNow, 0) }

type fakePVE struct {
	*httptest.Server
	mu     sync.Mutex
	bodies map[string][]byte
	fail   int
	delay  time.Duration
	hits   int
	paths  []string
}

func newFakePVE(t testing.TB) *fakePVE {
	t.Helper()
	f := &fakePVE{bodies: map[string][]byte{
		"vm":      fixture(t, "pve_resources_vm.json"),
		"nodes":   fixture(t, "pve_nodes.json"),
		"storage": fixture(t, "pve_resources_storage.json"),
	}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakePVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits++
	f.paths = append(f.paths, r.URL.RequestURI())
	fail, delay := f.fail, f.delay
	var body []byte
	switch {
	case r.URL.Path == "/api2/json/cluster/resources" && r.URL.Query().Get("type") == "vm":
		body = f.bodies["vm"]
	case r.URL.Path == "/api2/json/cluster/resources" && r.URL.Query().Get("type") == "storage":
		body = f.bodies["storage"]
	case r.URL.Path == "/api2/json/nodes":
		body = f.bodies["nodes"]
	}
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if r.Header.Get("Authorization") != pveAuth {
		http.Error(w, "no ticket", http.StatusUnauthorized)
		return
	}
	if fail != 0 {
		http.Error(w, "boom", fail)
		return
	}
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.Write(body)
}

func (f *fakePVE) set(key string, body []byte) {
	f.mu.Lock()
	f.bodies[key] = body
	f.mu.Unlock()
}

func (f *fakePVE) setFail(code int) {
	f.mu.Lock()
	f.fail = code
	f.mu.Unlock()
}

func (f *fakePVE) edit(t testing.TB, key string, fn func([]map[string]any)) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(f.bodies[key], &env); err != nil {
		t.Fatal(err)
	}
	fn(env.Data)
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	f.bodies[key] = b
}

func setField(items []map[string]any, key string, id any, field string, v any) {
	for _, it := range items {
		if it[key] == id {
			it[field] = v
		}
	}
}

func (f *fakePVE) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw}))
}

type fakePBS struct {
	*httptest.Server
	mu    sync.Mutex
	usage []byte
	snaps map[string][]byte
	tasks []json.RawMessage
	fail  int
	reqs  []string
}

func newFakePBS(t testing.TB) *fakePBS {
	t.Helper()
	f := &fakePBS{
		usage: fixture(t, "pbs_datastore_usage.json"),
		snaps: map[string][]byte{"main": fixture(t, "pbs_snapshots_main.json"), "offsite": fixture(t, "pbs_snapshots_offsite.json")},
	}
	var env struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(fixture(t, "pbs_tasks_errors.json"), &env); err != nil {
		t.Fatal(err)
	}
	f.tasks = env.Data
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakePBS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.URL.RequestURI())
	if r.Header.Get("Authorization") != pbsAuth {
		http.Error(w, "authentication failed", http.StatusUnauthorized)
		return
	}
	if f.fail != 0 {
		http.Error(w, "boom", f.fail)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path
	switch {
	case p == "/api2/json/status/datastore-usage":
		w.Write(f.usage)
	case strings.HasPrefix(p, "/api2/json/admin/datastore/") && strings.HasSuffix(p, "/snapshots"):
		store := strings.TrimSuffix(strings.TrimPrefix(p, "/api2/json/admin/datastore/"), "/snapshots")
		b, ok := f.snaps[store]
		if !ok {
			http.Error(w, "no such datastore", http.StatusBadRequest)
			return
		}
		w.Write(b)
	case p == "/api2/json/nodes/localhost/tasks":
		q := r.URL.Query()
		start, _ := strconv.Atoi(q.Get("start"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		page := []json.RawMessage{}
		for i := start; i < len(f.tasks) && i < start+limit; i++ {
			page = append(page, f.tasks[i])
		}
		out, _ := json.Marshal(map[string]any{"data": page, "total": len(f.tasks)})
		w.Write(out)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakePBS) setFail(code int) {
	f.mu.Lock()
	f.fail = code
	f.mu.Unlock()
}

func (f *fakePBS) setTasks(ts []json.RawMessage) {
	f.mu.Lock()
	f.tasks = ts
	f.mu.Unlock()
}
