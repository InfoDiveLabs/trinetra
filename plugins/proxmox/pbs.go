package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxDatastores = 8
	taskPageSize  = 100
	maxTaskPages  = 10
)

var datastoreName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// Datastore is one PBS datastore with its usage.
type Datastore struct {
	Name                 string
	Used, Total, UsedPct float64
}

// Snap is one backup snapshot.
type Snap struct {
	Store, Type, ID, Comment, Verify string
	Time                             int64
	Size                             float64
}

// BackupTask is one PBS backup task.
type BackupTask struct {
	Store, Type, ID, Status, UPID string
	Start, End                    int64
}

// Failed reports whether the task ended with an error; warnings do not count.
func (t BackupTask) Failed() bool {
	return t.Status != "" && t.Status != "OK" && !strings.HasPrefix(t.Status, "WARNINGS")
}

func parseDatastores(raw []byte) ([]Datastore, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []Datastore
	for _, it := range items {
		var r struct {
			Store string `json:"store"`
			Total num    `json:"total"`
			Used  num    `json:"used"`
		}
		if json.Unmarshal(it, &r) != nil || !datastoreName.MatchString(r.Store) {
			continue
		}
		out = append(out, Datastore{Name: r.Store, Used: float64(r.Used), Total: float64(r.Total), UsedPct: pct(r.Used, r.Total)})
	}
	return out, nil
}

func parseSnapshots(store string, raw []byte) ([]Snap, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []Snap
	for _, it := range items {
		var r struct {
			Type         string `json:"backup-type"`
			ID           string `json:"backup-id"`
			Time         num    `json:"backup-time"`
			Size         num    `json:"size"`
			Comment      string `json:"comment"`
			Verification *struct {
				State string `json:"state"`
			} `json:"verification"`
		}
		if json.Unmarshal(it, &r) != nil || r.Type == "" || r.ID == "" {
			continue
		}
		s := Snap{Store: store, Type: r.Type, ID: r.ID, Time: int64(r.Time), Size: float64(r.Size), Comment: r.Comment}
		if r.Verification != nil {
			s.Verify = r.Verification.State
		}
		out = append(out, s)
	}
	return out, nil
}

func unescapeWorkerID(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseTasks(raw []byte) ([]BackupTask, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []BackupTask
	for _, it := range items {
		var r struct {
			UPID     string `json:"upid"`
			Type     string `json:"worker_type"`
			WorkerID string `json:"worker_id"`
			Start    num    `json:"starttime"`
			End      num    `json:"endtime"`
			Status   string `json:"status"`
		}
		if json.Unmarshal(it, &r) != nil || r.Type != "backup" {
			continue
		}
		t := BackupTask{UPID: r.UPID, Start: int64(r.Start), End: int64(r.End), Status: r.Status}
		wid := unescapeWorkerID(r.WorkerID)
		store, rest, hasRest := strings.Cut(wid, ":")
		t.Store = store
		if hasRest {
			if typ, id, ok := strings.Cut(rest, "/"); ok {
				t.Type, t.ID = typ, id
			} else {
				t.ID = rest
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// PBSData is one poll of the Proxmox Backup Server API.
type PBSData struct {
	Configured              bool
	Datastores              []Datastore
	Snaps                   []Snap
	Tasks                   []BackupTask
	DSErr, SnapErr, TaskErr error
}

func fetchPBS(ctx context.Context, c *apiClient, now time.Time, maxAge time.Duration) PBSData {
	d := PBSData{Configured: true}
	d.Datastores, d.DSErr = fetchParsed(ctx, c, "/api2/json/status/datastore-usage", nil, parseDatastores)
	if d.DSErr == nil {
		var errs []string
		for i, ds := range d.Datastores {
			if i == maxDatastores {
				errs = append(errs, fmt.Sprintf("only the first %d datastores are checked", maxDatastores))
				break
			}
			snaps, err := fetchParsed(ctx, c, "/api2/json/admin/datastore/"+url.PathEscape(ds.Name)+"/snapshots", nil,
				func(b []byte) ([]Snap, error) { return parseSnapshots(ds.Name, b) })
			if err != nil {
				errs = append(errs, "datastore "+ds.Name+": "+describeErr(err))
				continue
			}
			d.Snaps = append(d.Snaps, snaps...)
		}
		if len(errs) > 0 {
			d.SnapErr = fmt.Errorf("%s", strings.Join(errs, "; "))
		}
	}
	since := now.Add(-maxAge).Unix()
	for page := 0; page < maxTaskPages; page++ {
		q := url.Values{"typefilter": {"backup"}, "errors": {"1"}, "since": {strconv.FormatInt(since, 10)},
			"limit": {strconv.Itoa(taskPageSize)}, "start": {strconv.Itoa(page * taskPageSize)}}
		raw, err := c.get(ctx, "/api2/json/nodes/localhost/tasks", q)
		if err == nil {
			var ts []BackupTask
			var n int
			if items, derr := decodeList(raw); derr != nil {
				err = derr
			} else {
				n = len(items)
				ts, err = parseTasks(raw)
			}
			if err == nil {
				d.Tasks = append(d.Tasks, ts...)
				if n < taskPageSize {
					break
				}
				continue
			}
		}
		d.TaskErr = err
		break
	}
	sort.SliceStable(d.Tasks, func(i, j int) bool { return d.Tasks[i].Start > d.Tasks[j].Start })
	return d
}
