// Package fakeproxmox is a fake Proxmox VE and Proxmox Backup Server API whose request validation and
// response shapes are checked against the official API schemas (testdata/schema.json).
package fakeproxmox

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Options configures one fake server.
type Options struct {
	TokenID string
	Secret  string
	// NoSystemAudit makes a PBS token see only its own tasks, as a token without Sys.Audit on /system/tasks does.
	NoSystemAudit bool
	// NoNamespaceList makes the PBS namespace listing answer 403, as a token without audit access on the datastore does.
	NoNamespaceList bool
}

// Fake is one fake API server (PVE or PBS) over a mutable Data set.
type Fake struct {
	product string
	opts    Options
	mu      sync.Mutex
	data    *Data
	reqs    []string
}

// NewPVE returns a Proxmox VE handler.
func NewPVE(d *Data, o Options) *Fake {
	if o.TokenID == "" {
		o.TokenID, o.Secret = PVETokenID, PVESecret
	}
	return &Fake{product: "pve", opts: o, data: d.clone()}
}

// NewPBS returns a Proxmox Backup Server handler.
func NewPBS(d *Data, o Options) *Fake {
	if o.TokenID == "" {
		o.TokenID, o.Secret = PBSTokenID, PBSSecret
	}
	return &Fake{product: "pbs", opts: o, data: d.clone()}
}

// StartTLS serves f from an httptest TLS server.
func (f *Fake) StartTLS() *httptest.Server { return httptest.NewTLSServer(f) }

// Update mutates the served data under the server lock.
func (f *Fake) Update(fn func(*Data)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.data)
}

// Requests returns the request URIs seen so far.
func (f *Fake) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *Fake) authHeader() string {
	if f.product == "pve" {
		return "PVEAPIToken=" + f.opts.TokenID + "=" + f.opts.Secret
	}
	return "PBSAPIToken=" + f.opts.TokenID + ":" + f.opts.Secret
}

func (f *Fake) writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.WriteHeader(code)
	w.Write(b)
}

func (f *Fake) fail(w http.ResponseWriter, code int, msg string, errs []string) {
	if f.product == "pve" {
		body := map[string]any{"data": nil}
		if len(errs) > 0 {
			m := map[string]string{}
			for _, e := range errs {
				k, v, _ := strings.Cut(e, ": ")
				m[k] = v
			}
			body["errors"] = m
		}
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(body)
		return
	}
	if len(errs) > 0 {
		msg = "parameter verification errors\n\n" + strings.Join(errs, "\n")
	}
	f.writeJSON(w, code, map[string]any{"data": nil, "message": msg})
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.URL.RequestURI())
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(f.authHeader())) != 1 {
		f.fail(w, http.StatusUnauthorized, "authentication failed", nil)
		return
	}
	if r.Method != http.MethodGet {
		f.fail(w, http.StatusNotImplemented, "Method '"+r.Method+" "+r.URL.Path+"' not implemented", nil)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api2/json")
	if !ok {
		f.fail(w, http.StatusNotFound, "not found", nil)
		return
	}
	var out map[string]any
	var code int
	var msg string
	var errs []string
	if f.product == "pve" {
		out, code, msg, errs = f.servePVE(rest, r.URL.Query())
	} else {
		out, code, msg, errs = f.servePBS(rest, r.URL.Query())
	}
	if code != http.StatusOK {
		f.fail(w, code, msg, errs)
		return
	}
	f.writeJSON(w, http.StatusOK, out)
}

func (f *Fake) servePVE(path string, q url.Values) (map[string]any, int, string, []string) {
	d := f.data
	switch path {
	case "/version":
		if errs := checkParams("pve", "/version", q, nil); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		return map[string]any{"data": map[string]any{"version": "8.3.2", "release": "8.3", "repoid": "3e76eec21c4a14a7"}}, http.StatusOK, "", nil
	case "/nodes":
		if errs := checkParams("pve", "/nodes", q, nil); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		items := []any{}
		for _, n := range d.Nodes {
			items = append(items, n.listing())
		}
		sortBy(items, "node")
		return map[string]any{"data": items}, http.StatusOK, "", nil
	case "/cluster/resources":
		if errs := checkParams("pve", "/cluster/resources", q, nil); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		typ := q.Get("type")
		items := []any{}
		if typ == "" || typ == "node" {
			for _, n := range d.Nodes {
				items = append(items, n.resource())
			}
		}
		if typ == "" || typ == "vm" {
			for _, g := range d.Guests {
				items = append(items, g.resource())
			}
		}
		if typ == "" || typ == "storage" {
			for _, s := range d.Storages {
				items = append(items, s.resource())
			}
		}
		return map[string]any{"data": items}, http.StatusOK, "", nil
	}
	return nil, http.StatusNotImplemented, "Method 'GET " + path + "' not implemented", nil
}

func sortBy(items []any, key string) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].(map[string]any)[key].(string) < items[j].(map[string]any)[key].(string)
	})
}

func (f *Fake) servePBS(path string, q url.Values) (map[string]any, int, string, []string) {
	d := f.data
	switch {
	case path == "/status/datastore-usage":
		if errs := checkParams("pbs", path, q, nil); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		items := []any{}
		for _, ds := range d.Datastores {
			items = append(items, ds.usage())
		}
		return map[string]any{"data": items}, http.StatusOK, "", nil
	case strings.HasPrefix(path, "/admin/datastore/") && strings.HasSuffix(path, "/namespace"):
		return f.namespaces(path, q)
	case strings.HasPrefix(path, "/admin/datastore/") && strings.HasSuffix(path, "/snapshots"):
		store := strings.TrimSuffix(strings.TrimPrefix(path, "/admin/datastore/"), "/snapshots")
		if errs := checkParams("pbs", "/admin/datastore/{store}/snapshots", q, map[string]string{"store": store}); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		known := false
		for _, ds := range d.Datastores {
			known = known || ds.Name == store
		}
		if !known {
			return nil, http.StatusBadRequest, "unable to open datastore '" + store + "' - datastore '" + store + "' does not exist", nil
		}
		for _, ds := range d.Datastores {
			if ds.Name == store && (ds.Error != "" || ds.Unmounted) {
				return nil, http.StatusBadRequest, "unable to open datastore '" + store + "' - datastore is not available", nil
			}
		}
		items := []any{}
		for i, s := range d.Snapshots {
			if s.Store != store || s.NS != q.Get("ns") || (q.Get("backup-type") != "" && q.Get("backup-type") != s.Type) || (q.Get("backup-id") != "" && q.Get("backup-id") != s.ID) {
				continue
			}
			items = append(items, s.item(i))
		}
		return map[string]any{"data": items}, http.StatusOK, "", nil
	case strings.HasPrefix(path, "/nodes/") && strings.HasSuffix(path, "/tasks"):
		node := strings.TrimSuffix(strings.TrimPrefix(path, "/nodes/"), "/tasks")
		if errs := checkParams("pbs", "/nodes/{node}/tasks", q, map[string]string{"node": node}); len(errs) > 0 {
			return nil, http.StatusBadRequest, "", errs
		}
		if node != "localhost" && node != pbsNodeName {
			return nil, http.StatusBadRequest, "no such node '" + node + "'", nil
		}
		return f.tasks(q), http.StatusOK, "", nil
	}
	return nil, http.StatusNotFound, "no such file or directory", nil
}

func (f *Fake) namespaces(path string, q url.Values) (map[string]any, int, string, []string) {
	store := strings.TrimSuffix(strings.TrimPrefix(path, "/admin/datastore/"), "/namespace")
	if errs := checkParams("pbs", "/admin/datastore/{store}/namespace", q, map[string]string{"store": store}); len(errs) > 0 {
		return nil, http.StatusBadRequest, "", errs
	}
	if f.opts.NoNamespaceList {
		return nil, http.StatusForbidden, "permission check failed", nil
	}
	known := false
	for _, ds := range f.data.Datastores {
		known = known || ds.Name == store
	}
	if !known {
		return nil, http.StatusBadRequest, "unable to open datastore '" + store + "' - datastore '" + store + "' does not exist", nil
	}
	parent := q.Get("parent")
	depth := int64(7)
	if v, err := strconv.ParseInt(q.Get("max-depth"), 10, 64); err == nil {
		depth = v
	}
	var matched []Namespace
	if parent == "" {
		matched = append(matched, Namespace{Store: store})
	}
	for _, n := range f.data.Namespaces {
		rel, ok := n.NS, true
		if parent != "" {
			rel, ok = strings.CutPrefix(n.NS, parent+"/")
		}
		if n.Store != store || !ok || rel == "" || int64(strings.Count(rel, "/")+1) > depth {
			continue
		}
		matched = append(matched, n)
	}
	sort.SliceStable(matched, func(i, j int) bool { return matched[i].NS < matched[j].NS })
	items := []any{}
	for _, n := range matched {
		it := map[string]any{"ns": n.NS}
		if n.Comment != "" {
			it["comment"] = n.Comment
		}
		items = append(items, it)
	}
	return map[string]any{"data": items}, http.StatusOK, "", nil
}

func (f *Fake) tasks(q url.Values) map[string]any {
	type seqTask struct {
		Task
		seq int
	}
	var all []seqTask
	for i, t := range f.data.Tasks {
		all = append(all, seqTask{t, i})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Start > all[j].Start })
	num := func(k string, def int64) int64 {
		if v, err := strconv.ParseInt(q.Get(k), 10, 64); err == nil {
			return v
		}
		return def
	}
	since, until := num("since", 0), num("until", 0)
	limit, start := num("limit", 50), num("start", 0)
	statuses := map[string]bool{}
	for _, s := range q["statusfilter"] {
		statuses[s] = true
	}
	var matched []seqTask
	for _, t := range all {
		state := taskState(t.Task)
		switch {
		case f.opts.NoSystemAudit && t.User != f.opts.TokenID:
		case q.Get("since") != "" && t.Start < since:
		case q.Get("until") != "" && t.Start > until:
		case q.Get("typefilter") != "" && !strings.Contains(t.Type, q.Get("typefilter")):
		case q.Get("userfilter") != "" && !strings.Contains(t.User, q.Get("userfilter")):
		case q.Get("store") != "" && !strings.HasPrefix(t.WorkerID, q.Get("store")):
		case parseBool(q.Get("running")) && t.Status != "":
		case parseBool(q.Get("errors")) && state != "error":
		case len(statuses) > 0 && !statuses[state]:
		default:
			matched = append(matched, t)
		}
	}
	items := []any{}
	for i, t := range matched {
		if int64(i) < start {
			continue
		}
		if limit > 0 && int64(len(items)) >= limit {
			break
		}
		items = append(items, t.item(pbsNodeName, t.seq))
	}
	return map[string]any{"data": items, "total": len(matched)}
}

func taskState(t Task) string {
	switch {
	case t.Status == "":
		return "unknown"
	case t.Status == "OK":
		return "ok"
	case strings.HasPrefix(t.Status, "WARNINGS"):
		return "warning"
	}
	return "error"
}
