package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/plugins/proxmox/internal/fakeproxmox"
)

func schemaCfg(pveURL, pbsURL string) map[string]any {
	c := map[string]any{"interval": "40ms", "verify_tls": false, "backup_max_age": "26h"}
	if pveURL != "" {
		c["url"], c["token_id"], c["token_secret"] = pveURL, fakeproxmox.PVETokenID, fakeproxmox.PVESecret
	}
	if pbsURL != "" {
		c["pbs_url"], c["pbs_token_id"], c["pbs_token_secret"] = pbsURL, fakeproxmox.PBSTokenID, fakeproxmox.PBSSecret
	}
	return c
}

func TestAgainstSchemaFake(t *testing.T) {
	d := fakeproxmox.DefaultData(fixedClock())
	pve, pbs := fakeproxmox.NewPVE(d, fakeproxmox.Options{}), fakeproxmox.NewPBS(d, fakeproxmox.Options{})
	ps, bs := pve.StartTLS(), pbs.StartTLS()
	defer ps.Close()
	defer bs.Close()

	h, _ := start(t, schemaCfg(ps.URL, bs.URL), nil)
	waitFor(t, "series", func() bool {
		return publishedHas(h, "vm.100.up", "vm.200.up", "node.pve1.cpu_pct", "node.pve2.mem_pct", "storage.pve1.local.used_pct")
	})
	waitFor(t, "status ok", func() bool { return h.Status().State == "ok" })
	msg := h.Status().Message
	if !strings.Contains(msg, "3 nodes") || !strings.Contains(msg, "2 datastores") {
		t.Fatalf("status = %+v", h.Status())
	}
	waitFor(t, "alerts", func() bool {
		return hasAlert(h, "node.pve3.offline", "critical") && hasAlert(h, "backup.main.failed", "") && hasAlert(h, "backup.offsite.failed", "") &&
			hasAlert(h, "backup.101.stale", "")
	})
	if hasAlert(h, "vm.100.down", "") || hasAlert(h, "vm.200.down", "") {
		t.Fatal("running guests alerted as down")
	}
	for _, r := range pve.Requests() {
		if strings.Contains(r, "unknown") {
			t.Fatalf("unexpected request %s", r)
		}
	}
}

func TestSchemaFakeRequestsAreAccepted(t *testing.T) {
	d := fakeproxmox.DefaultData(fixedClock())
	pve, pbs := fakeproxmox.NewPVE(d, fakeproxmox.Options{}), fakeproxmox.NewPBS(d, fakeproxmox.Options{})
	ps, bs := pve.StartTLS(), pbs.StartTLS()
	defer ps.Close()
	defer bs.Close()
	tc, _ := tlsConfig(false, "")
	pc, _ := newClient(ps.URL, "PVEAPIToken="+fakeproxmox.PVETokenID+"="+fakeproxmox.PVESecret, tc, 5*time.Second)
	bc, _ := newClient(bs.URL, "PBSAPIToken="+fakeproxmox.PBSTokenID+":"+fakeproxmox.PBSSecret, tc, 5*time.Second)
	ctx := context.Background()

	pd := fetchPVE(ctx, pc)
	if pd.GuestsErr != nil || pd.NodesErr != nil || pd.StorageErr != nil {
		t.Fatalf("pve errors: %v %v %v", pd.GuestsErr, pd.NodesErr, pd.StorageErr)
	}
	if len(pd.Nodes) != 3 || len(pd.Guests) != 7 {
		t.Fatalf("pve: %d nodes %d guests (template must be skipped)", len(pd.Nodes), len(pd.Guests))
	}
	var off, shared int
	for _, n := range pd.Nodes {
		if !n.Online {
			off++
		}
	}
	for _, s := range pd.Storage {
		if s.Shared {
			shared++
		}
	}
	if off != 1 || shared != 1 {
		t.Fatalf("offline nodes %d, shared storages %d", off, shared)
	}

	bd := fetchPBS(ctx, bc, fixedClock(), 26*time.Hour)
	if bd.DSErr != nil || bd.SnapErr != nil || bd.TaskErr != nil {
		t.Fatalf("pbs errors: %v %v %v", bd.DSErr, bd.SnapErr, bd.TaskErr)
	}
	var failed int
	for _, tk := range bd.Tasks {
		if tk.Failed() {
			failed++
			if tk.Store == "" || tk.Type == "" || tk.ID == "" {
				t.Errorf("failed task not decoded: %+v", tk)
			}
		}
	}
	if failed != 2 {
		t.Fatalf("failed tasks = %d, want 2 (%+v)", failed, bd.Tasks)
	}
	verify := map[string]int{}
	for _, s := range bd.Snaps {
		verify[s.Verify]++
	}
	if verify["ok"] == 0 || verify["failed"] != 1 {
		t.Fatalf("verify states = %v", verify)
	}
	for _, r := range pbs.Requests() {
		u, _ := url.Parse(r)
		if strings.HasSuffix(u.Path, "/tasks") && u.Query().Get("errors") == "" {
			t.Fatalf("tasks request without errors filter: %s", r)
		}
	}
}

func TestSchemaFakeTokenWithoutSystemAudit(t *testing.T) {
	d := fakeproxmox.DefaultData(fixedClock())
	pbs := fakeproxmox.NewPBS(d, fakeproxmox.Options{NoSystemAudit: true})
	bs := pbs.StartTLS()
	defer bs.Close()
	tc, _ := tlsConfig(false, "")
	bc, _ := newClient(bs.URL, "PBSAPIToken="+fakeproxmox.PBSTokenID+":"+fakeproxmox.PBSSecret, tc, 5*time.Second)
	bd := fetchPBS(context.Background(), bc, fixedClock(), 26*time.Hour)
	if bd.TaskErr != nil || len(bd.Tasks) != 0 {
		t.Fatalf("tasks = %v err %v", bd.Tasks, bd.TaskErr)
	}
}

func TestFixturesMatchOfficialSchema(t *testing.T) {
	cases := []struct{ file, product, path string }{
		{"pve_resources_vm.json", "pve", "/cluster/resources"},
		{"pve_resources_storage.json", "pve", "/cluster/resources"},
		{"pve_nodes.json", "pve", "/nodes"},
		{"pbs_datastore_usage.json", "pbs", "/status/datastore-usage"},
		{"pbs_snapshots_main.json", "pbs", "/admin/datastore/{store}/snapshots"},
		{"pbs_snapshots_offsite.json", "pbs", "/admin/datastore/{store}/snapshots"},
		{"pbs_tasks_errors.json", "pbs", "/nodes/{node}/tasks"},
		{"pbs_datastore_usage_unavailable.json", "pbs", "/status/datastore-usage"},
		{"pbs_namespaces_main.json", "pbs", "/admin/datastore/{store}/namespace"},
		{"pbs_snapshots_main_prod.json", "pbs", "/admin/datastore/{store}/snapshots"},
	}
	for _, c := range cases {
		var env struct {
			Data any `json:"data"`
		}
		if err := json.Unmarshal(fixture(t, c.file), &env); err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if errs := fakeproxmox.ValidateResponse(c.product, c.path, env.Data); len(errs) > 0 {
			t.Errorf("%s does not match the official schema:\n  %s", c.file, strings.Join(errs, "\n  "))
		}
	}
}

func TestParseAcceptsSchemaBooleans(t *testing.T) {
	gs, err := parseGuests([]byte(`[{"id":"qemu/9","type":"qemu","vmid":9,"name":"t","node":"n","status":"stopped","template":true},
{"id":"qemu/8","type":"qemu","vmid":8,"name":"w","node":"n","status":"running","template":false,"cpu":0.5,"mem":1,"maxmem":2}]`))
	if err != nil || len(gs) != 1 || gs[0].VMID != "8" {
		t.Fatalf("guests = %+v err %v", gs, err)
	}
	ss, err := parseStorages([]byte(`[{"id":"storage/n/s","type":"storage","storage":"s","node":"n","status":"available","shared":true,"disk":1,"maxdisk":4}]`))
	if err != nil || len(ss) != 1 || !ss[0].Shared {
		t.Fatalf("storages = %+v err %v", ss, err)
	}
}

func TestDocsSayPBSTokenNeedsTaskAudit(t *testing.T) {
	for _, f := range []string{"plugin.json", "README.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "/system/tasks") {
			t.Errorf("%s does not say the PBS token needs Sys.Audit on /system/tasks to see backup tasks", f)
		}
	}
}
