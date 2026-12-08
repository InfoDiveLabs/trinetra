package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxDatastores = 8
	maxNamespaces = 64
	nsMaxDepth    = 7
	taskPageSize  = 100
	maxTaskPages  = 10
)

var (
	datastoreName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	namespaceName = regexp.MustCompile(`^(?:[A-Za-z0-9_][A-Za-z0-9._-]*/){0,7}[A-Za-z0-9_][A-Za-z0-9._-]*$`)
)

// Datastore is one PBS datastore with its usage.
type Datastore struct {
	Name                 string
	Used, Total, UsedPct float64
	// Err is the error the API reports for the store; Unavailable is also set for an unmounted store.
	Err         string
	Unavailable bool
}

// Reason is why the datastore is unavailable.
func (d Datastore) Reason() string {
	if d.Err != "" {
		return d.Err
	}
	return "not mounted"
}

// Snap is one backup snapshot; NS is empty in the root namespace.
type Snap struct {
	Store, NS, Type, ID, Comment, Verify string
	Time                                 int64
	Size                                 float64
}

// BackupTask is one PBS backup task.
type BackupTask struct {
	Store, NS, Type, ID, Status, UPID string
	Start, End                        int64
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
			Store       string `json:"store"`
			Total       num    `json:"total"`
			Used        num    `json:"used"`
			Error       string `json:"error"`
			MountStatus string `json:"mount-status"`
		}
		if json.Unmarshal(it, &r) != nil || !datastoreName.MatchString(r.Store) {
			continue
		}
		ds := Datastore{Name: r.Store, Err: strings.TrimSpace(r.Error)}
		ds.Unavailable = ds.Err != "" || r.MountStatus == "notmounted"
		if !ds.Unavailable {
			ds.Used, ds.Total, ds.UsedPct = float64(r.Used), float64(r.Total), pct(r.Used, r.Total)
		}
		out = append(out, ds)
	}
	return out, nil
}

func parseNamespaces(raw []byte) ([]string, error) {
	items, err := decodeList(raw)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, it := range items {
		var r struct {
			NS string `json:"ns"`
		}
		if json.Unmarshal(it, &r) != nil || (r.NS != "" && !namespaceName.MatchString(r.NS)) {
			continue
		}
		out = append(out, r.NS)
	}
	return out, nil
}

func parseSnapshots(store, ns string, raw []byte) ([]Snap, error) {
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
		s := Snap{Store: store, NS: ns, Type: r.Type, ID: r.ID, Time: int64(r.Time), Size: float64(r.Size), Comment: r.Comment}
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
			if i := strings.LastIndex(rest, ":"); i >= 0 {
				t.NS, rest = rest[:i], rest[i+1:]
			}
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
	// NSNotes explains datastores whose namespaces could not be listed, so only their root namespace is checked.
	NSNotes []string
}

const nsDeniedNote = "namespace listing refused (HTTP 403), so only the root namespace is checked: grant the token Datastore.Audit on /datastore/%s with propagate"

func fetchSnapshots(ctx context.Context, c *apiClient, store, ns string) ([]Snap, error) {
	var q url.Values
	if ns != "" {
		q = url.Values{"ns": {ns}}
	}
	return fetchParsed(ctx, c, "/api2/json/admin/datastore/"+url.PathEscape(store)+"/snapshots", q,
		func(b []byte) ([]Snap, error) { return parseSnapshots(store, ns, b) })
}

// listNamespaces returns the namespaces of a datastore, root first; a refused listing, or a server without namespaces, gives only the root.
func listNamespaces(ctx context.Context, c *apiClient, store string) (nss []string, denied bool, err error) {
	q := url.Values{"max-depth": {strconv.Itoa(nsMaxDepth)}}
	nss, err = fetchParsed(ctx, c, "/api2/json/admin/datastore/"+url.PathEscape(store)+"/namespace", q, parseNamespaces)
	var ae *apiError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusForbidden:
			return []string{""}, true, nil
		case http.StatusNotFound, http.StatusNotImplemented:
			return []string{""}, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	sort.Strings(nss)
	out := []string{""}
	for _, n := range nss {
		if n != "" {
			out = append(out, n)
		}
	}
	return out, false, nil
}

func fetchPBS(ctx context.Context, c *apiClient, now time.Time, maxAge time.Duration) PBSData {
	d := PBSData{Configured: true}
	d.Datastores, d.DSErr = fetchParsed(ctx, c, "/api2/json/status/datastore-usage", nil, parseDatastores)
	if d.DSErr == nil {
		var errs []string
		fetched, capped := 0, false
		for i, ds := range d.Datastores {
			if i == maxDatastores {
				errs = append(errs, fmt.Sprintf("only the first %d datastores are checked", maxDatastores))
				break
			}
			if ds.Unavailable {
				continue
			}
			nss, denied, err := listNamespaces(ctx, c, ds.Name)
			if err != nil {
				errs = append(errs, "datastore "+ds.Name+": namespaces: "+describeErr(err))
				continue
			}
			if denied {
				d.NSNotes = append(d.NSNotes, "datastore "+ds.Name+": "+fmt.Sprintf(nsDeniedNote, ds.Name))
			}
			for _, ns := range nss {
				if fetched == maxNamespaces {
					capped = true
					break
				}
				fetched++
				snaps, err := fetchSnapshots(ctx, c, ds.Name, ns)
				if err != nil {
					errs = append(errs, "datastore "+ds.Name+nsSuffix(ns)+": "+describeErr(err))
					continue
				}
				d.Snaps = append(d.Snaps, snaps...)
			}
		}
		if capped {
			errs = append(errs, fmt.Sprintf("only the first %d namespaces are checked", maxNamespaces))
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

func nsSuffix(ns string) string {
	if ns == "" {
		return ""
	}
	return " namespace " + ns
}
