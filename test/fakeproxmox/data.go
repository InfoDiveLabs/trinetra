package fakeproxmox

import (
	"fmt"
	"strings"
	"time"
)

// Default credentials accepted by NewPVE and NewPBS.
const (
	PVETokenID  = "monitor@pve!trinetra"
	PVESecret   = "b9d1e3a5-2c4f-4a6b-8d7e-0f1a2b3c4d5e"
	PBSTokenID  = "monitor@pbs!trinetra"
	PBSSecret   = "7f3c9a21-5b8d-4e60-9c1a-d2e4f6a8b0c3"
	pbsNodeName = "pbs"
)

const (
	gib = int64(1) << 30
	tib = int64(1) << 40
)

// Node is one PVE cluster node.
type Node struct {
	Name   string
	Online bool
	CPU    float64
	MaxCPU int
	Mem    int64
	MaxMem int64
	Uptime int64
}

// Guest is one qemu VM or lxc container.
type Guest struct {
	VMID     int
	Name     string
	Type     string
	Node     string
	Status   string
	Template bool
	CPU      float64
	MaxCPU   int
	Mem      int64
	MaxMem   int64
	Disk     int64
	MaxDisk  int64
	Uptime   int64
}

// Storage is one storage as reported for one node.
type Storage struct {
	Name    string
	Node    string
	Plugin  string
	Content string
	Shared  bool
	Status  string
	Disk    int64
	MaxDisk int64
}

// Datastore is one PBS datastore.
type Datastore struct {
	Name  string
	Total int64
	Used  int64
	// Error makes the usage listing report an error for the store and omit its sizes.
	Error string
	// Unmounted reports a removable datastore that is not mounted.
	Unmounted bool
}

// Namespace is one backup namespace below the root of a datastore; NS is the slash-separated path.
type Namespace struct {
	Store, NS, Comment string
}

// Snapshot is one PBS backup snapshot; Verify is "ok", "failed" or empty for never verified.
type Snapshot struct {
	Store, NS, Type, ID string
	Time                int64
	Size                int64
	Comment             string
	Verify              string
	Protected           bool
	Owner               string
}

// Task is one PBS worker task; Status is empty while the task runs.
type Task struct {
	Type, WorkerID, User, Status string
	Start, End                   int64
	PID                          int
}

// Data is everything the fake serves.
type Data struct {
	Now        time.Time
	Nodes      []Node
	Guests     []Guest
	Storages   []Storage
	Datastores []Datastore
	Namespaces []Namespace
	Snapshots  []Snapshot
	Tasks      []Task
}

// DefaultData returns a small realistic cluster: three PVE nodes (one offline), qemu and lxc guests including a
// template and stopped ones, local and shared storage, two PBS datastores with verified, failed-verify and
// unverified snapshots, and backup tasks that finished ok, with warnings, with errors, and one still running.
func DefaultData(now time.Time) *Data {
	d := &Data{Now: now}
	d.Nodes = []Node{
		{"pve1", true, 0.0612, 8, 21 * gib, 64 * gib, 1209600},
		{"pve2", true, 0.2234, 16, 38 * gib, 128 * gib, 604800},
		{"pve3", false, 0, 0, 0, 0, 0},
	}
	d.Guests = []Guest{
		{100, "web01", "qemu", "pve1", "running", false, 0.0412, 4, 2 * gib, 4 * gib, 0, 32 * gib, 864321},
		{101, "db01", "qemu", "pve1", "running", false, 0.3105, 8, 12 * gib, 16 * gib, 0, 100 * gib, 3600},
		{102, "old-test", "qemu", "pve2", "stopped", false, 0, 2, 0, 2 * gib, 0, 16 * gib, 0},
		{900, "debian-template", "qemu", "pve1", "stopped", true, 0, 2, 0, 2 * gib, 0, 8 * gib, 0},
		{200, "dns", "lxc", "pve2", "running", false, 0.0021, 1, 96 << 20, 512 << 20, 1 * gib, 4 * gib, 1209000},
		{201, "cache", "lxc", "pve2", "running", false, 0.0187, 2, 700 << 20, 1 * gib, 2 * gib, 8 * gib, 86400},
		{202, "scratch", "lxc", "pve2", "stopped", false, 0, 1, 0, 512 << 20, 0, 4 * gib, 0},
		{300, "legacy-app", "qemu", "pve3", "unknown", false, 0, 4, 0, 8 * gib, 0, 64 * gib, 0},
	}
	for _, n := range []string{"pve1", "pve2", "pve3"} {
		on := n != "pve3"
		local := Storage{Name: "local", Node: n, Plugin: "dir", Content: "iso,vztmpl,backup", Status: "unknown"}
		lvm := Storage{Name: "local-lvm", Node: n, Plugin: "lvmthin", Content: "rootdir,images", Status: "unknown"}
		nfs := Storage{Name: "nfs-shared", Node: n, Plugin: "nfs", Content: "iso,backup,images", Shared: true, Status: "unknown"}
		if on {
			local.Status, local.Disk, local.MaxDisk = "available", 14*gib, 98*gib
			lvm.Status, lvm.Disk, lvm.MaxDisk = "available", 120*gib, 350*gib
			nfs.Status, nfs.Disk, nfs.MaxDisk = "available", 640*gib, 2*tib
		}
		d.Storages = append(d.Storages, local, lvm, nfs)
	}
	d.Datastores = []Datastore{
		{Name: "main", Total: 4 * tib, Used: 1500295136256},
		{Name: "offsite", Total: 2 * tib, Used: 1900378987520},
	}
	hour := int64(3600)
	n := now.Unix()
	snap := func(store, typ, id string, ago int64, size int64, comment, verify string, prot bool) {
		d.Snapshots = append(d.Snapshots, Snapshot{Store: store, Type: typ, ID: id, Time: n - ago, Size: size,
			Comment: comment, Verify: verify, Protected: prot, Owner: "monitor@pbs"})
	}
	snap("main", "vm", "100", 3*hour, 5*gib, "web01", "ok", false)
	snap("main", "vm", "100", 27*hour, 5*gib, "web01", "ok", false)
	snap("main", "vm", "100", 51*hour, 5*gib, "web01", "", false)
	snap("main", "vm", "101", 80*hour, 30*gib, "db01", "failed", false)
	snap("main", "ct", "200", 5*hour, 1*gib, "dns", "ok", true)
	snap("main", "ct", "201", 6*hour, 2*gib, "cache", "", false)
	snap("main", "host", "gateway", 30*hour, 2*gib, "", "ok", false)
	snap("offsite", "vm", "100", 28*hour, 5*gib, "web01", "", false)
	snap("offsite", "ct", "200", 29*hour, 1*gib, "dns", "", false)
	task := func(typ, wid, user string, startAgo, dur int64, status string) {
		t := Task{Type: typ, WorkerID: wid, User: user, Start: n - startAgo, Status: status, PID: 41000 + len(d.Tasks)}
		if status != "" {
			t.End = t.Start + dur
		}
		d.Tasks = append(d.Tasks, t)
	}
	task("backup", "main:vm/100", "monitor@pbs", 3*hour, 58, "OK")
	task("backup", "main:ct/200", "monitor@pbs", 5*hour, 21, "OK")
	task("backup", "main:ct/201", "monitor@pbs", 6*hour, 33, "WARNINGS: 1")
	task("backup", "main:vm/101", "monitor@pbs", 8*hour, 143, "backup finished with errors: unable to read disk")
	task("verify", "main", "root@pam", 10*hour, 600, "OK")
	task("backup", "offsite:ct/200", "monitor@pbs", 12*hour, 2, "connection error: timed out")
	task("garbage_collection", "main", "root@pam", 20*hour, 900, "OK")
	task("backup", "main:vm/100", "monitor@pbs", 27*hour, 61, "OK")
	task("backup", "offsite:vm/100", "monitor@pbs", 28*hour, 70, "OK")
	task("prune", "main", "root@pam", 40*hour, 3, "OK")
	task("backup", "main:vm/101", "monitor@pbs", 56*hour, 120, "OK")
	task("backup", "main:vm/100", "monitor@pbs", 51*hour, 60, "OK")
	task("backup", "main:host/gateway", "monitor@pbs", 30*hour, 15, "OK")
	task("backup", "main:vm/100", "monitor@pbs", 60, 0, "")
	return d
}

func (d *Data) clone() *Data {
	c := *d
	c.Nodes = append([]Node(nil), d.Nodes...)
	c.Guests = append([]Guest(nil), d.Guests...)
	c.Storages = append([]Storage(nil), d.Storages...)
	c.Datastores = append([]Datastore(nil), d.Datastores...)
	c.Namespaces = append([]Namespace(nil), d.Namespaces...)
	c.Snapshots = append([]Snapshot(nil), d.Snapshots...)
	c.Tasks = append([]Task(nil), d.Tasks...)
	return &c
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (n Node) resource() map[string]any {
	r := map[string]any{"id": "node/" + n.Name, "type": "node", "node": n.Name, "status": "offline"}
	if n.Online {
		r["status"] = "online"
		r["cpu"], r["maxcpu"], r["mem"], r["maxmem"] = n.CPU, n.MaxCPU, n.Mem, n.MaxMem
		r["disk"], r["maxdisk"], r["uptime"] = 14*gib, 98*gib, n.Uptime
		r["level"], r["cgroup-mode"] = "", 2
	}
	return r
}

func (n Node) listing() map[string]any {
	r := n.resource()
	if n.Online {
		delete(r, "disk")
		delete(r, "maxdisk")
		delete(r, "cgroup-mode")
		r["ssl_fingerprint"] = "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"
	}
	return r
}

func (g Guest) resource() map[string]any {
	r := map[string]any{
		"id": fmt.Sprintf("%s/%d", g.Type, g.VMID), "type": g.Type, "vmid": g.VMID, "name": g.Name, "node": g.Node,
		"status": g.Status, "template": b2i(g.Template), "maxcpu": g.MaxCPU, "maxmem": g.MaxMem, "maxdisk": g.MaxDisk,
		"cpu": g.CPU, "mem": g.Mem, "disk": g.Disk, "uptime": g.Uptime,
	}
	if g.Status == "running" {
		r["diskread"], r["diskwrite"] = 123456789, 98765432
		r["netin"], r["netout"] = 5544332211, 1122334455
	}
	return r
}

func (s Storage) resource() map[string]any {
	r := map[string]any{
		"id": "storage/" + s.Node + "/" + s.Name, "type": "storage", "storage": s.Name, "node": s.Node,
		"plugintype": s.Plugin, "content": s.Content, "shared": b2i(s.Shared), "status": s.Status,
	}
	if s.Status == "available" {
		r["disk"], r["maxdisk"] = s.Disk, s.MaxDisk
	}
	return r
}

func escapeID(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '@' || c == '!' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, `\x%02x`, c)
	}
	return b.String()
}

func (t Task) upid(node string, seq int) string {
	return fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%08X:%s:%s:%s:", node, t.PID, 0x100+seq, 0x6750A000+seq, t.Start, t.Type, escapeID(t.WorkerID), t.User)
}

func (t Task) item(node string, seq int) map[string]any {
	r := map[string]any{
		"upid": t.upid(node, seq), "node": node, "pid": t.PID, "pstart": 0x100 + seq, "starttime": t.Start,
		"worker_type": t.Type, "worker_id": t.WorkerID, "user": t.User,
	}
	if t.Status != "" {
		r["status"], r["endtime"] = t.Status, t.End
	}
	return r
}

func (ds Datastore) usage() map[string]any {
	if ds.Error != "" || ds.Unmounted {
		r := map[string]any{"store": ds.Name, "backend-type": "filesystem", "mount-status": "notmounted"}
		if ds.Error != "" {
			r["mount-status"] = "nonremovable"
			r["error"] = ds.Error
		}
		return r
	}
	return map[string]any{
		"store": ds.Name, "total": ds.Total, "used": ds.Used, "avail": ds.Total - ds.Used,
		"backend-type": "filesystem", "mount-status": "nonremovable",
		"gc-status": map[string]any{
			"disk-bytes": ds.Used, "disk-chunks": ds.Used / (4 << 20), "index-data-bytes": ds.Used * 3, "index-file-count": 412,
			"pending-bytes": 0, "pending-chunks": 0, "removed-bad": 0, "removed-bytes": 8 * gib, "removed-chunks": 2048, "still-bad": 0,
		},
		"history": []any{0.31, 0.32, 0.32}, "history-start": 1733000000, "history-delta": 1800,
	}
}

func (s Snapshot) item(seq int) map[string]any {
	r := map[string]any{
		"backup-type": s.Type, "backup-id": s.ID, "backup-time": s.Time, "size": s.Size, "owner": s.Owner,
		"protected": s.Protected, "files": []any{"index.json.blob", "drive-scsi0.img.fidx", "qemu-server.conf.blob"},
	}
	if s.Comment != "" {
		r["comment"] = s.Comment
	}
	if s.Verify != "" {
		r["verification"] = map[string]any{"state": s.Verify, "upid": Task{Type: "verify", WorkerID: s.Store, User: "root@pam", Start: s.Time + 600, PID: 50000 + seq}.upid(pbsNodeName, 900+seq)}
	}
	return r
}
