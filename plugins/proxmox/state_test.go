package main

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func pveFromFixtures(t testing.TB) PVEData {
	t.Helper()
	gs, err := parseGuests(dataOf(t, fixture(t, "pve_resources_vm.json")))
	if err != nil {
		t.Fatal(err)
	}
	ns, _ := parseNodes(dataOf(t, fixture(t, "pve_nodes.json")))
	ss, _ := parseStorages(dataOf(t, fixture(t, "pve_resources_storage.json")))
	return PVEData{Configured: true, Guests: gs, Nodes: ns, Storage: ss}
}

func pbsFromFixtures(t testing.TB) PBSData {
	t.Helper()
	ds, _ := parseDatastores(dataOf(t, fixture(t, "pbs_datastore_usage.json")))
	var snaps []Snap
	for _, s := range []string{"main", "offsite"} {
		v, err := parseSnapshots(s, "", dataOf(t, fixture(t, "pbs_snapshots_"+s+".json")))
		if err != nil {
			t.Fatal(err)
		}
		snaps = append(snaps, v...)
	}
	ts, _ := parseTasks(dataOf(t, fixture(t, "pbs_tasks_errors.json")))
	return PBSData{Configured: true, Datastores: ds, Snaps: snaps, Tasks: ts}
}

func opts() alertOpts {
	return alertOpts{fullPct: 90, maxAge: 26 * time.Hour, now: fixedClock()}
}

func keys(ops []Op) string {
	var out []string
	for _, o := range ops {
		p := "+"
		if o.Resolve {
			p = "-"
		}
		out = append(out, p+o.Key)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func setStatus(pve *PVEData, vmid, status string) {
	for i := range pve.Guests {
		if pve.Guests[i].VMID == vmid {
			pve.Guests[i].Status = status
		}
	}
}

func clonePVE(p PVEData) PVEData {
	p.Guests = append([]Guest(nil), p.Guests...)
	p.Nodes = append([]Node(nil), p.Nodes...)
	p.Storage = append([]Storage(nil), p.Storage...)
	return p
}

func TestDownAlertLifecycle(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "" {
		t.Fatalf("first poll raised %q; guests stopped at start must be ignored", got)
	}
	p2 := clonePVE(pve)
	setStatus(&p2, "100", "stopped")
	ops := e.evaluate(&Data{PVE: p2}, opts())
	if keys(ops) != "+vm.100.down" || ops[0].Severity != "critical" || !strings.Contains(ops[0].Title, "web01") {
		t.Fatalf("ops = %+v", ops)
	}
	if got := keys(e.evaluate(&Data{PVE: p2}, opts())); got != "" {
		t.Fatalf("repeat poll re-raised %q", got)
	}
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "-vm.100.down" {
		t.Fatalf("recovery ops = %q", got)
	}
	setStatus(&pve, "201", "running")
	e.evaluate(&Data{PVE: pve}, opts())
	setStatus(&pve, "201", "stopped")
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "+vm.201.down" {
		t.Fatalf("guest seen running then stopped: %q", got)
	}
}

func TestDownAlertDeletedGuestResolves(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	e.evaluate(&Data{PVE: pve}, opts())
	p2 := clonePVE(pve)
	setStatus(&p2, "101", "stopped")
	e.evaluate(&Data{PVE: p2}, opts())
	p3 := clonePVE(pve)
	p3.Guests = p3.Guests[:1]
	if got := keys(e.evaluate(&Data{PVE: p3}, opts())); got != "-vm.101.down" {
		t.Fatalf("deleted guest ops = %q", got)
	}
}

func TestDownAlertWatchList(t *testing.T) {
	e := newEngine()
	o := opts()
	o.watch = map[string]bool{"101": true}
	pve := pveFromFixtures(t)
	e.evaluate(&Data{PVE: pve}, o)
	p2 := clonePVE(pve)
	setStatus(&p2, "100", "stopped")
	if got := keys(e.evaluate(&Data{PVE: p2}, o)); got != "" {
		t.Fatalf("unwatched guest alerted: %q", got)
	}
	setStatus(&p2, "101", "stopped")
	if got := keys(e.evaluate(&Data{PVE: p2}, o)); got != "+vm.101.down" {
		t.Fatalf("watched guest ops = %q", got)
	}
}

func TestOfflineNodeSuppressesGuestAlerts(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	e.evaluate(&Data{PVE: pve}, opts())
	p2 := clonePVE(pve)
	p2.Nodes[1] = Node{Name: "pve2", Status: "offline"}
	setStatus(&p2, "200", "stopped")
	ops := e.evaluate(&Data{PVE: p2}, opts())
	if keys(ops) != "+node.pve2.offline" || ops[0].Severity != "critical" {
		t.Fatalf("ops = %+v", ops)
	}
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "-node.pve2.offline" {
		t.Fatalf("recovery ops = %q", got)
	}
}

func TestStorageFullAlert(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "" {
		t.Fatalf("healthy storage raised %q", got)
	}
	p2 := clonePVE(pve)
	for i := range p2.Storage {
		switch {
		case p2.Storage[i].ID == "nfs-media":
			p2.Storage[i].UsedPct = 91
		case p2.Storage[i].ID == "local" && p2.Storage[i].Node == "pve2":
			p2.Storage[i].UsedPct = 98
		}
	}
	ops := e.evaluate(&Data{PVE: p2}, opts())
	if keys(ops) != "+storage.nfs-media.full +storage.pve2.local.full" {
		t.Fatalf("ops = %q", keys(ops))
	}
	sev := map[string]string{}
	for _, o := range ops {
		sev[o.Key] = o.Severity
	}
	if sev["storage.nfs-media.full"] != "warning" || sev["storage.pve2.local.full"] != "critical" {
		t.Fatalf("severities = %v", sev)
	}
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "-storage.nfs-media.full -storage.pve2.local.full" {
		t.Fatalf("recovery = %q", got)
	}
}

func TestFailedFetchKeepsAlertsAndSuppressesNew(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	e.evaluate(&Data{PVE: pve}, opts())
	p2 := clonePVE(pve)
	setStatus(&p2, "100", "stopped")
	e.evaluate(&Data{PVE: p2}, opts())

	broken := PVEData{Configured: true, GuestsErr: fmt.Errorf("500"), NodesErr: fmt.Errorf("500"), StorageErr: fmt.Errorf("500")}
	if got := keys(e.evaluate(&Data{PVE: broken}, opts())); got != "" {
		t.Fatalf("outage changed alerts: %q", got)
	}
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "-vm.100.down" {
		t.Fatalf("recovery after outage = %q", got)
	}
}

func TestRevertAllowsRetry(t *testing.T) {
	e := newEngine()
	pve := pveFromFixtures(t)
	e.evaluate(&Data{PVE: pve}, opts())
	p2 := clonePVE(pve)
	setStatus(&p2, "100", "stopped")
	ops := e.evaluate(&Data{PVE: p2}, opts())
	e.revert(ops[0])
	if got := keys(e.evaluate(&Data{PVE: p2}, opts())); got != "+vm.100.down" {
		t.Fatalf("raise not retried after revert: %q", got)
	}
	ops = e.evaluate(&Data{PVE: pve}, opts())
	e.revert(ops[0])
	if got := keys(e.evaluate(&Data{PVE: pve}, opts())); got != "-vm.100.down" {
		t.Fatalf("resolve not retried after revert: %q", got)
	}
}

func TestBackupAlerts(t *testing.T) {
	e := newEngine()
	d := &Data{PVE: pveFromFixtures(t), PBS: pbsFromFixtures(t)}
	ops := e.evaluate(d, opts())
	if keys(ops) != "+backup.101.stale +backup.main.failed +backup.offsite.failed" {
		t.Fatalf("ops = %q", keys(ops))
	}
	for _, o := range ops {
		if o.Key == "backup.101.stale" && (!strings.Contains(o.Body, "db01") || !strings.Contains(o.Body, "2d")) {
			t.Errorf("stale body = %q", o.Body)
		}
		if o.Key == "backup.main.failed" && !strings.Contains(o.Body, "101") {
			t.Errorf("failed body = %q", o.Body)
		}
	}

	d2 := &Data{PVE: d.PVE, PBS: d.PBS}
	d2.PBS.Snaps = append(append([]Snap(nil), d.PBS.Snaps...), Snap{Store: "main", Type: "vm", ID: "101", Time: fixedNow - 600})
	if got := keys(e.evaluate(d2, opts())); got != "-backup.101.stale -backup.main.failed" {
		t.Fatalf("a newer successful backup must resolve failed and stale: %q", got)
	}
}

func TestBackupStaleOnlyForKnownGuests(t *testing.T) {
	e := newEngine()
	d := &Data{PVE: pveFromFixtures(t), PBS: pbsFromFixtures(t)}
	for _, o := range e.evaluate(d, opts()) {
		if strings.Contains(o.Key, "555") {
			t.Fatalf("deleted guest alerted: %+v", o)
		}
	}
	e = newEngine()
	only := &Data{PBS: pbsFromFixtures(t)}
	if got := keys(e.evaluate(only, opts())); !strings.Contains(got, "+backup.555.stale") && !strings.Contains(got, "+backup.101.stale") {
		t.Fatalf("PBS-only setup should alert on every stale group: %q", got)
	}
}

func TestBackupFetchErrorKeepsAlerts(t *testing.T) {
	e := newEngine()
	d := &Data{PVE: pveFromFixtures(t), PBS: pbsFromFixtures(t)}
	e.evaluate(d, opts())
	bad := &Data{PVE: d.PVE, PBS: PBSData{Configured: true, DSErr: fmt.Errorf("x"), SnapErr: fmt.Errorf("x"), TaskErr: fmt.Errorf("x")}}
	if got := keys(e.evaluate(bad, opts())); got != "" {
		t.Fatalf("PBS outage changed alerts: %q", got)
	}
	gone := &Data{PVE: d.PVE}
	if got := keys(e.evaluate(gone, opts())); got != "-backup.101.stale -backup.main.failed -backup.offsite.failed" {
		t.Fatalf("PBS unconfigured must resolve its alerts: %q", got)
	}
}

func bigPVE(guests, nodes, storages int) PVEData {
	var d PVEData
	d.Configured = true
	for i := 0; i < guests; i++ {
		d.Guests = append(d.Guests, Guest{VMID: fmt.Sprint(1000 + i), Name: fmt.Sprintf("g%d", i), Type: "qemu", Node: "n0", Status: "running", CPUPct: float64(i%97) + 0.5, MemPct: 10})
	}
	for i := 0; i < nodes; i++ {
		d.Nodes = append(d.Nodes, Node{Name: fmt.Sprintf("node-%02d", i), Online: true, Status: "online", CPUPct: 5, MemPct: 5})
	}
	for i := 0; i < storages; i++ {
		d.Storage = append(d.Storage, Storage{ID: fmt.Sprintf("st%d", i), Node: "node-00", Active: true, UsedPct: 10})
	}
	return d
}

func TestSeriesCapOnLargeCluster(t *testing.T) {
	var sel selector
	d := bigPVE(500, 40, 120)
	picked, lim := sel.pick(d.Guests, nil)
	m, lim := buildSeries(&d, picked, lim)
	if len(m) > 200 {
		t.Fatalf("%d series, host cap is 200", len(m))
	}
	if lim.GuestsShown != 40 || lim.GuestsTotal != 500 || lim.NodesShown > 16 || lim.NodesTotal != 40 || lim.StorageTotal != 120 {
		t.Fatalf("limits = %+v", lim)
	}
	for name := range m {
		if !manifest.MetricPattern.MatchString(name) {
			t.Fatalf("series name %q is not valid", name)
		}
	}
	if _, ok := m["vm.1096.cpu_pct"]; !ok {
		t.Errorf("busiest guest missing from series")
	}
}

func TestSelectorIsStableAndHonoursWatch(t *testing.T) {
	var sel selector
	d := bigPVE(100, 1, 1)
	first, _ := sel.pick(d.Guests, map[string]bool{"1000": true})
	if len(first) != maxGuestSeries {
		t.Fatalf("picked %d", len(first))
	}
	seen := map[string]bool{}
	for _, g := range first {
		seen[g.VMID] = true
	}
	if !seen["1000"] {
		t.Fatal("watched guest not selected despite lowest CPU")
	}
	for i := range d.Guests {
		d.Guests[i].CPUPct = float64(100 - i)
	}
	second, _ := sel.pick(d.Guests, map[string]bool{"1000": true})
	for _, g := range second {
		if !seen[g.VMID] {
			t.Fatalf("guest %s displaced a published one; series would churn past the host cap", g.VMID)
		}
	}
	d.Guests = d.Guests[10:]
	third, _ := sel.pick(d.Guests, nil)
	if len(third) != maxGuestSeries {
		t.Fatalf("freed slots not refilled: %d", len(third))
	}
}

func TestSeriesValuesAndNames(t *testing.T) {
	var sel selector
	d := pveFromFixtures(t)
	d.Nodes[0].Name = "PVE 1/a"
	picked, lim := sel.pick(d.Guests, nil)
	m, _ := buildSeries(&d, picked, lim)
	for name := range m {
		if !manifest.MetricPattern.MatchString(name) {
			t.Fatalf("series name %q is not valid", name)
		}
	}
	if !near(m["vm.100.cpu_pct"], 4.12) || m["vm.100.up"] != 1 || m["vm.201.up"] != 0 {
		t.Fatalf("vm series = %v", m)
	}
	if _, ok := m["vm.201.cpu_pct"]; ok {
		t.Fatal("stopped guest publishes cpu")
	}
	if !near(m["node.pve_1_a.cpu_pct"], 8.73) {
		t.Fatalf("node series = %v", m)
	}
	if !near(m["storage.pve1.local-lvm.used_pct"], 30) || m["storage.pve1.nfs-media.used_pct"] == 0 {
		t.Fatalf("storage series = %v", m)
	}
}
