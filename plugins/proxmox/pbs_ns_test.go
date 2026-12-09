package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/plugins/proxmox/internal/fakeproxmox"
)

func pbsClient(t *testing.T, f *fakeproxmox.Fake) (*apiClient, func()) {
	t.Helper()
	s := f.StartTLS()
	tc, _ := tlsConfig(false, "")
	c, err := newClient(s.URL, "PBSAPIToken="+fakeproxmox.PBSTokenID+":"+fakeproxmox.PBSSecret, tc, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c, s.Close
}

func nsData() *fakeproxmox.Data {
	d := fakeproxmox.DefaultData(fixedClock())
	d.Namespaces = []fakeproxmox.Namespace{{Store: "main", NS: "prod"}, {Store: "main", NS: "prod/db"}}
	n := fixedClock().Unix()
	for i, ns := range []string{"prod", "prod/db"} {
		d.Snapshots = append(d.Snapshots, fakeproxmox.Snapshot{Store: "main", NS: ns, Type: "vm", ID: "100", Time: n - int64(i+1)*600,
			Size: 1 << 30, Comment: "web01 " + ns, Owner: "monitor@pbs"})
	}
	return d
}

func snapRequests(f *fakeproxmox.Fake) int {
	n := 0
	for _, r := range f.Requests() {
		if u, _ := url.Parse(r); strings.HasSuffix(u.Path, "/snapshots") {
			n++
		}
	}
	return n
}

func TestPBSNamespacesSnapshotsFetchedPerNS(t *testing.T) {
	f := fakeproxmox.NewPBS(nsData(), fakeproxmox.Options{})
	c, closeFn := pbsClient(t, f)
	defer closeFn()
	bd := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if bd.DSErr != nil || bd.SnapErr != nil {
		t.Fatalf("errors: %v %v", bd.DSErr, bd.SnapErr)
	}
	byNS := map[string]int{}
	for _, s := range bd.Snaps {
		if s.Store == "main" {
			byNS[s.NS]++
		}
	}
	if byNS["prod"] != 1 || byNS["prod/db"] != 1 || byNS[""] != 7 {
		t.Fatalf("main snapshots by namespace = %v", byNS)
	}
	listed := 0
	for _, r := range f.Requests() {
		if strings.Contains(r, "/main/namespace") {
			listed++
			if !strings.Contains(r, "max-depth=7") {
				t.Errorf("namespace listing without max depth: %s", r)
			}
		}
	}
	if listed != 1 {
		t.Fatalf("main namespace listings = %d, want 1 recursive request", listed)
	}
	if groupKey("", "vm", "100") != "/vm/100" || groupKey("prod/db", "vm", "100") != "prod/db/vm/100" {
		t.Fatal("group key must be ns/type/id")
	}
}

func TestPBSNamespaceCap(t *testing.T) {
	d := fakeproxmox.DefaultData(fixedClock())
	for i := 0; i < 69; i++ {
		d.Namespaces = append(d.Namespaces, fakeproxmox.Namespace{Store: "main", NS: fmt.Sprintf("ns%02d", i)})
	}
	f := fakeproxmox.NewPBS(d, fakeproxmox.Options{})
	c, closeFn := pbsClient(t, f)
	defer closeFn()
	bd := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if bd.SnapErr == nil || !strings.Contains(bd.SnapErr.Error(), "only the first 64") {
		t.Fatalf("SnapErr = %v", bd.SnapErr)
	}
	if n := snapRequests(f); n != maxNamespaces {
		t.Fatalf("snapshot requests = %d, want %d", n, maxNamespaces)
	}
}

func TestPBSNamespaceListForbiddenFallsBackToRoot(t *testing.T) {
	f := fakeproxmox.NewPBS(nsData(), fakeproxmox.Options{NoNamespaceList: true})
	s := f.StartTLS()
	defer s.Close()
	h, _ := start(t, schemaCfg("", s.URL), nil)
	waitFor(t, "status", func() bool { return strings.Contains(h.Status().Message, "Datastore.Audit") })
	if st := h.Status(); st.State != "degraded" {
		t.Fatalf("status = %+v", st)
	}
	waitFor(t, "published snapshots", func() bool { return snapRequests(f) >= 2 })
	for _, a := range h.Alerts() {
		if strings.Contains(a.Key, "namespace") {
			t.Fatalf("namespace alert %q", a.Key)
		}
	}
	for _, r := range f.Requests() {
		if strings.Contains(r, "ns=") {
			t.Fatalf("namespace snapshot fetched after a refused listing: %s", r)
		}
	}
}

func TestPBSNamespaceForbiddenKeepsRootSnapshots(t *testing.T) {
	f := fakeproxmox.NewPBS(nsData(), fakeproxmox.Options{NoNamespaceList: true})
	c, closeFn := pbsClient(t, f)
	defer closeFn()
	bd := fetchPBS(context.Background(), c, fixedClock(), 26*time.Hour)
	if bd.SnapErr != nil || bd.DSErr != nil {
		t.Fatalf("errors: %v %v", bd.DSErr, bd.SnapErr)
	}
	for _, s := range bd.Snaps {
		if s.NS != "" {
			t.Fatalf("non-root snapshot %+v", s)
		}
	}
	if len(bd.Snaps) != 9 || len(bd.NSNotes) != 2 || !strings.Contains(bd.NSNotes[0], "Datastore.Audit") {
		t.Fatalf("snaps = %d notes = %v", len(bd.Snaps), bd.NSNotes)
	}
}

func TestPBSUnavailableDatastoreAlerts(t *testing.T) {
	d := fakeproxmox.DefaultData(fixedClock())
	d.Datastores = append(d.Datastores,
		fakeproxmox.Datastore{Name: "usb", Unmounted: true},
		fakeproxmox.Datastore{Name: "broken", Error: "unable to open chunk store 'broken' - No such file or directory"})
	f := fakeproxmox.NewPBS(d, fakeproxmox.Options{})
	s := f.StartTLS()
	defer s.Close()
	h, _ := start(t, schemaCfg("", s.URL), nil)

	waitFor(t, "alerts", func() bool {
		return hasAlert(h, "pbs.usb.unavailable", "warning") && hasAlert(h, "pbs.broken.unavailable", "warning")
	})
	for _, a := range h.Alerts() {
		if a.Key == "pbs.broken.unavailable" && !strings.Contains(a.Body, "No such file or directory") {
			t.Fatalf("body = %q", a.Body)
		}
		if a.Key == "pbs.usb.unavailable" && !strings.Contains(a.Body, "not mounted") {
			t.Fatalf("body = %q", a.Body)
		}
	}
	if hasAlert(h, "pbs.main.unavailable", "") {
		t.Fatal("healthy datastore alerted")
	}
	for _, p := range h.Published() {
		for name := range p.Metrics {
			if strings.Contains(name, "usb") || strings.Contains(name, "broken") {
				t.Fatalf("series %q for an unavailable datastore", name)
			}
		}
	}
	for _, r := range f.Requests() {
		if strings.Contains(r, "/usb/") || strings.Contains(r, "/broken/") {
			t.Fatalf("request for an unavailable datastore: %s", r)
		}
	}

	f.Update(func(d *fakeproxmox.Data) {
		for i := range d.Datastores {
			d.Datastores[i].Unmounted, d.Datastores[i].Error = false, ""
		}
	})
	waitFor(t, "resolved", func() bool { return hasResolve(h, "pbs.usb.unavailable") && hasResolve(h, "pbs.broken.unavailable") })
}

func TestParseDatastoresUnavailable(t *testing.T) {
	ds, err := parseDatastores(dataOf(t, fixture(t, "pbs_datastore_usage_unavailable.json")))
	if err != nil || len(ds) != 4 {
		t.Fatalf("datastores = %+v, %v", ds, err)
	}
	if ds[0].Unavailable || ds[1].Unavailable {
		t.Fatalf("healthy datastores flagged: %+v", ds[:2])
	}
	if !ds[2].Unavailable || ds[2].Err != "" {
		t.Fatalf("unmounted = %+v", ds[2])
	}
	if !ds[3].Unavailable || !strings.Contains(ds[3].Err, "chunk store") || ds[3].UsedPct != 0 {
		t.Fatalf("errored = %+v", ds[3])
	}
}

func TestParseSnapshotsNS(t *testing.T) {
	ss, err := parseSnapshots("main", "prod", dataOf(t, fixture(t, "pbs_snapshots_main_prod.json")))
	if err != nil || len(ss) != 1 || ss[0].NS != "prod" || ss[0].Store != "main" {
		t.Fatalf("snapshots = %+v, %v", ss, err)
	}
}

func TestParseNamespaces(t *testing.T) {
	ns, err := parseNamespaces(dataOf(t, fixture(t, "pbs_namespaces_main.json")))
	if err != nil || len(ns) != 3 || ns[0] != "" || ns[1] != "prod" || ns[2] != "prod/db" {
		t.Fatalf("namespaces = %q, %v", ns, err)
	}
	bad, _ := parseNamespaces([]byte(`[{"ns":"../etc"},{"ns":"ok"},{"ns":"a//b"}]`))
	if len(bad) != 1 || bad[0] != "ok" {
		t.Fatalf("invalid namespaces kept: %q", bad)
	}
}

func TestParseTasksNamespace(t *testing.T) {
	ts, err := parseTasks([]byte(`[{"upid":"u","worker_type":"backup","worker_id":"main:prod\\x2fdb:vm\\x2f100","starttime":1,"endtime":2,"status":"OK"},
{"upid":"v","worker_type":"backup","worker_id":"main:vm\\x2f101","starttime":1,"endtime":2,"status":"OK"}]`))
	if err != nil || len(ts) != 2 {
		t.Fatalf("tasks = %+v, %v", ts, err)
	}
	if ts[0].Store != "main" || ts[0].NS != "prod/db" || ts[0].Type != "vm" || ts[0].ID != "100" || ts[1].NS != "" || ts[1].ID != "101" {
		t.Fatalf("tasks = %+v", ts)
	}
}

func TestStaleAndFailedKeepNamespacesApart(t *testing.T) {
	d := &Data{PBS: PBSData{Configured: true, Datastores: []Datastore{{Name: "main"}}}}
	old := int64(fixedNow - 40*3600)
	d.PBS.Snaps = []Snap{
		{Store: "main", NS: "", Type: "vm", ID: "100", Time: fixedNow - 60},
		{Store: "main", NS: "prod", Type: "vm", ID: "100", Time: old},
	}
	got := staleBackups(d, fixedClock(), 26*time.Hour)
	if len(got) != 1 || got[0].Key != "backup.prod.100.stale" || !strings.Contains(got[0].Name, "prod/vm/100") {
		t.Fatalf("stale = %+v", got)
	}
	d.PBS.Tasks = []BackupTask{{Store: "main", NS: "prod", Type: "vm", ID: "100", Status: "boom", Start: fixedNow - 3600}}
	if f := failedBackups(&d.PBS, fixedClock(), 26*time.Hour); len(f["main"]) != 1 {
		t.Fatalf("failed = %v (a root snapshot must not mask a failed backup in another namespace)", f)
	}
}

func TestViewShowsNamespaceAndUnavailable(t *testing.T) {
	d := &Data{At: fixedClock(), PBS: PBSData{Configured: true,
		Datastores: []Datastore{{Name: "main", Used: 1, Total: 2, UsedPct: 50}, {Name: "usb", Unavailable: true}, {Name: "bad", Unavailable: true, Err: "chunk store missing"}},
		Snaps:      []Snap{{Store: "main", NS: "prod/db", Type: "vm", ID: "100", Time: fixedNow - 60}, {Store: "main", Type: "ct", ID: "200", Time: fixedNow - 120}}}}
	var out string
	for _, w := range backupWidgets(&view{Data: d, Now: fixedClock()}) {
		out += fmt.Sprint(w.Table.Rows)
	}
	for _, want := range []string{"unavailable: chunk store missing", "unavailable: not mounted", "prod/db/vm/100"} {
		if !strings.Contains(out, want) {
			t.Errorf("panel lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "ct/200") || strings.Contains(out, "/ct/200") {
		t.Errorf("root namespace shown as a path: %s", out)
	}
}
