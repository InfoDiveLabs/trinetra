package fakeproxmox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

var testNow = time.Unix(1733640000, 0)

func get(t testing.TB, f *Fake, auth, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, b
}

func okGet(t testing.TB, f *Fake, path string) (any, map[string]any) {
	t.Helper()
	code, b := get(t, f, f.authHeader(), path)
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, code, b)
	}
	var env map[string]any
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	return env["data"], env
}

func TestResponsesMatchSchema(t *testing.T) {
	pve, pbs := NewPVE(DefaultData(testNow), Options{}), NewPBS(DefaultData(testNow), Options{})
	cases := []struct {
		f             *Fake
		product, path string
		url           string
	}{
		{pve, "pve", "/cluster/resources", "/api2/json/cluster/resources"},
		{pve, "pve", "/cluster/resources", "/api2/json/cluster/resources?type=vm"},
		{pve, "pve", "/cluster/resources", "/api2/json/cluster/resources?type=storage"},
		{pve, "pve", "/cluster/resources", "/api2/json/cluster/resources?type=node"},
		{pve, "pve", "/nodes", "/api2/json/nodes"},
		{pve, "pve", "/version", "/api2/json/version"},
		{pbs, "pbs", "/status/datastore-usage", "/api2/json/status/datastore-usage"},
		{pbs, "pbs", "/admin/datastore/{store}/snapshots", "/api2/json/admin/datastore/main/snapshots"},
		{pbs, "pbs", "/admin/datastore/{store}/snapshots", "/api2/json/admin/datastore/offsite/snapshots"},
		{pbs, "pbs", "/nodes/{node}/tasks", "/api2/json/nodes/localhost/tasks"},
		{pbs, "pbs", "/nodes/{node}/tasks", "/api2/json/nodes/localhost/tasks?typefilter=backup&errors=1&since=1733000000&limit=100&start=0"},
		{pbs, "pbs", "/nodes/{node}/tasks", "/api2/json/nodes/localhost/tasks?limit=0&running=true"},
	}
	for _, c := range cases {
		data, _ := okGet(t, c.f, c.url)
		if errs := ValidateResponse(c.product, c.path, data); len(errs) > 0 {
			t.Errorf("%s: %s", c.url, strings.Join(errs, "\n  "))
		}
		if a, ok := data.([]any); ok && len(a) == 0 && !strings.Contains(c.url, "running") {
			t.Errorf("%s: empty", c.url)
		}
	}
}

func nsFake(o Options) *Fake {
	d := DefaultData(testNow)
	d.Datastores = append(d.Datastores, Datastore{Name: "usb", Unmounted: true}, Datastore{Name: "broken", Error: "unable to open chunk store"})
	d.Namespaces = []Namespace{{Store: "main", NS: "prod", Comment: "production"}, {Store: "main", NS: "prod/db"}, {Store: "main", NS: "prod/db/x"}}
	d.Snapshots = append(d.Snapshots, Snapshot{Store: "main", NS: "prod", Type: "vm", ID: "100", Time: testNow.Unix() - 60, Size: gib, Owner: "monitor@pbs"})
	return NewPBS(d, o)
}

func TestNamespacesAndUnavailableMatchSchema(t *testing.T) {
	f := nsFake(Options{})
	for _, c := range []struct{ path, url string }{
		{"/admin/datastore/{store}/namespace", "/api2/json/admin/datastore/main/namespace"},
		{"/admin/datastore/{store}/namespace", "/api2/json/admin/datastore/main/namespace?max-depth=7"},
		{"/admin/datastore/{store}/namespace", "/api2/json/admin/datastore/main/namespace?parent=prod&max-depth=1"},
		{"/admin/datastore/{store}/snapshots", "/api2/json/admin/datastore/main/snapshots?ns=prod"},
		{"/status/datastore-usage", "/api2/json/status/datastore-usage"},
	} {
		data, _ := okGet(t, f, c.url)
		if errs := ValidateResponse("pbs", c.path, data); len(errs) > 0 {
			t.Errorf("%s: %s", c.url, strings.Join(errs, "\n  "))
		}
	}
	nsList := func(u string) []string {
		data, _ := okGet(t, f, u)
		var out []string
		for _, it := range data.([]any) {
			out = append(out, it.(map[string]any)["ns"].(string))
		}
		return out
	}
	if got := strings.Join(nsList("/api2/json/admin/datastore/main/namespace?max-depth=0"), ","); got != "" {
		t.Errorf("depth 0 = %q, want only the root", got)
	}
	if got := strings.Join(nsList("/api2/json/admin/datastore/main/namespace"), ","); got != ",prod,prod/db,prod/db/x" {
		t.Errorf("all = %q", got)
	}
	if got := strings.Join(nsList("/api2/json/admin/datastore/main/namespace?parent=prod&max-depth=1"), ","); got != "prod/db" {
		t.Errorf("parent prod depth 1 = %q", got)
	}
	data, _ := okGet(t, f, "/api2/json/admin/datastore/main/snapshots?ns=prod")
	if n := len(data.([]any)); n != 1 {
		t.Errorf("prod snapshots = %d", n)
	}
	data, _ = okGet(t, f, "/api2/json/admin/datastore/main/snapshots")
	if n := len(data.([]any)); n != 7 {
		t.Errorf("root snapshots = %d, want 7", n)
	}
	if code, _ := get(t, f, f.authHeader(), "/api2/json/admin/datastore/usb/snapshots"); code != http.StatusBadRequest {
		t.Errorf("unmounted store snapshots = %d", code)
	}
}

func TestNamespaceListForbidden(t *testing.T) {
	f := nsFake(Options{NoNamespaceList: true})
	if code, _ := get(t, f, f.authHeader(), "/api2/json/admin/datastore/main/namespace"); code != http.StatusForbidden {
		t.Fatalf("code = %d", code)
	}
	if code, _ := get(t, f, f.authHeader(), "/api2/json/admin/datastore/main/snapshots"); code != http.StatusOK {
		t.Fatalf("snapshots code = %d", code)
	}
}

func TestValidatorCatchesDrift(t *testing.T) {
	bad := []struct {
		name, product, path string
		data                string
	}{
		{"extra field strict", "pbs", "/status/datastore-usage", `[{"store":"main","backend-type":"filesystem","mount-status":"mounted","bogus":1}]`},
		{"string for integer", "pbs", "/status/datastore-usage", `[{"store":"main","backend-type":"filesystem","mount-status":"mounted","used":"5"}]`},
		{"missing required", "pbs", "/status/datastore-usage", `[{"store":"main"}]`},
		{"bad upid", "pbs", "/nodes/{node}/tasks", `[{"upid":"UPID:pbs:1:1:1:1:backup:x:u:","node":"pbs","pid":1,"pstart":1,"starttime":1,"worker_type":"backup","user":"u"}]`},
		{"enum", "pve", "/nodes", `[{"node":"a","status":"gone"}]`},
		{"verification state", "pbs", "/admin/datastore/{store}/snapshots", `[{"backup-type":"vm","backup-id":"1","backup-time":5,"files":[],"protected":false,"verification":{"state":"pending","upid":"x"}}]`},
	}
	for _, c := range bad {
		var v any
		if err := json.Unmarshal([]byte(c.data), &v); err != nil {
			t.Fatal(err)
		}
		if errs := ValidateResponse(c.product, c.path, v); len(errs) == 0 {
			t.Errorf("%s: validator accepted drift", c.name)
		}
	}
}

func TestAuthFormats(t *testing.T) {
	pve, pbs := NewPVE(DefaultData(testNow), Options{}), NewPBS(DefaultData(testNow), Options{})
	good := map[*Fake]string{
		pve: "PVEAPIToken=" + PVETokenID + "=" + PVESecret,
		pbs: "PBSAPIToken=" + PBSTokenID + ":" + PBSSecret,
	}
	paths := map[*Fake]string{pve: "/api2/json/nodes", pbs: "/api2/json/status/datastore-usage"}
	for f, h := range good {
		if code, _ := get(t, f, h, paths[f]); code != 200 {
			t.Errorf("%s: good header got %d", h, code)
		}
		wrong := []string{"", "Bearer " + h, strings.Replace(h, "=", " ", 1), strings.Replace(h, ":", "=", 1), h + "x", strings.ToLower(h)}
		wrong = append(wrong, strings.Replace(h, "PVEAPIToken", "PBSAPIToken", 1), strings.Replace(h, "PBSAPIToken", "PVEAPIToken", 1))
		for _, w := range wrong {
			if w == h {
				continue
			}
			if code, _ := get(t, f, w, paths[f]); code != http.StatusUnauthorized {
				t.Errorf("header %q got %d, want 401", w, code)
			}
		}
	}
	if code, _ := get(t, pve, good[pbs], paths[pve]); code != http.StatusUnauthorized {
		t.Errorf("PVE accepted a PBS header: %d", code)
	}
}

func TestUnknownQueryParamRejected(t *testing.T) {
	pve, pbs := NewPVE(DefaultData(testNow), Options{}), NewPBS(DefaultData(testNow), Options{})
	for _, c := range []struct {
		f    *Fake
		path string
	}{
		{pve, "/api2/json/cluster/resources?type=vm&limit=5"},
		{pve, "/api2/json/cluster/resources?type=bogus"},
		{pve, "/api2/json/nodes?type=vm"},
		{pbs, "/api2/json/nodes/localhost/tasks?typefilter=backup&worker_type=backup"},
		{pbs, "/api2/json/nodes/localhost/tasks?limit=ten"},
		{pbs, "/api2/json/nodes/localhost/tasks?errors=maybe"},
		{pbs, "/api2/json/nodes/localhost/tasks?statusfilter=broken"},
		{pbs, "/api2/json/status/datastore-usage?store=main"},
		{pbs, "/api2/json/admin/datastore/main/snapshots?limit=1"},
		{pbs, "/api2/json/admin/datastore/main/snapshots?backup-type=lxc"},
	} {
		if code, b := get(t, c.f, c.f.authHeader(), c.path); code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", c.path, code, b)
		}
	}
}

func TestTaskFilteringAndPagination(t *testing.T) {
	pbs := NewPBS(DefaultData(testNow), Options{})
	all, env := okGet(t, pbs, "/api2/json/nodes/localhost/tasks?limit=0")
	total := len(all.([]any))
	if int(env["total"].(float64)) != total || total < 10 {
		t.Fatalf("total %v vs %d items", env["total"], total)
	}
	var starts []float64
	var seen []string
	for off := 0; off < total; off += 4 {
		page, _ := okGet(t, pbs, "/api2/json/nodes/localhost/tasks?limit=4&start="+url.QueryEscape(itoa(off)))
		for _, it := range page.([]any) {
			m := it.(map[string]any)
			starts = append(starts, m["starttime"].(float64))
			seen = append(seen, m["upid"].(string))
		}
	}
	if len(seen) != total {
		t.Fatalf("paged %d tasks, want %d", len(seen), total)
	}
	for i := 1; i < len(starts); i++ {
		if starts[i] > starts[i-1] {
			t.Fatal("tasks not newest first")
		}
	}
	errsOnly, _ := okGet(t, pbs, "/api2/json/nodes/localhost/tasks?typefilter=backup&errors=1")
	if n := len(errsOnly.([]any)); n != 2 {
		t.Fatalf("errors=1 returned %d tasks, want 2", n)
	}
	for _, it := range errsOnly.([]any) {
		m := it.(map[string]any)
		if m["worker_type"] != "backup" || m["status"] == "OK" {
			t.Fatalf("filter leaked %v", m)
		}
	}
	recent, _ := okGet(t, pbs, "/api2/json/nodes/localhost/tasks?since="+itoa(int(testNow.Unix()-6*3600))+"&limit=0")
	for _, it := range recent.([]any) {
		if it.(map[string]any)["starttime"].(float64) < float64(testNow.Unix()-6*3600) {
			t.Fatal("since ignored")
		}
	}
}

func TestOwnTasksOnlyWithoutSystemAudit(t *testing.T) {
	pbs := NewPBS(DefaultData(testNow), Options{NoSystemAudit: true})
	data, _ := okGet(t, pbs, "/api2/json/nodes/localhost/tasks?limit=0")
	if n := len(data.([]any)); n != 0 {
		t.Fatalf("token without Sys.Audit saw %d foreign tasks", n)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestPBSPermissionsFromSchema(t *testing.T) {
	e, _ := lookup("pbs", "/nodes/{node}/tasks")
	d, _ := e.Permissions["description"].(string)
	if !strings.Contains(d, "Sys.Audit on /system/tasks") {
		t.Fatalf("schema permissions changed: %q", d)
	}
	e, _ = lookup("pbs", "/admin/datastore/{store}/snapshots")
	if d, _ = e.Permissions["description"].(string); !strings.Contains(d, "DATASTORE_AUDIT") {
		t.Fatalf("schema permissions changed: %q", d)
	}
}
