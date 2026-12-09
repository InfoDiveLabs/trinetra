package trinetra

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

// ZPool is one row of `zpool list -Hp`.
type ZPool struct {
	Name    string `json:"name"`
	Size    uint64 `json:"size"`
	Alloc   uint64 `json:"alloc"`
	Free    uint64 `json:"free"`
	FragPct int    `json:"frag_pct"`
	CapPct  int    `json:"cap_pct"`
	Health  string `json:"health"`
}

// ZStatus is the part of `zpool status -p` for one pool that the monitor uses. The error
// counters are the highest value on any vdev row, because zfs reports corrected errors only on
// the leaf device.
type ZStatus struct {
	State         string `json:"state"`
	ScanLine      string `json:"scan_line,omitempty"`
	LastScrubUnix int64  `json:"last_scrub_unix,omitempty"`
	Errors        string `json:"errors,omitempty"`
	ReadErr       uint64 `json:"read_err,omitempty"`
	WriteErr      uint64 `json:"write_err,omitempty"`
	CksumErr      uint64 `json:"cksum_err,omitempty"`
}

// Scrubbing reports whether a scrub or resilver is running or paused.
func (z ZStatus) Scrubbing() bool {
	return strings.Contains(z.ScanLine, "in progress") || strings.HasPrefix(z.ScanLine, "scrub paused")
}

var zpoolListArgs = []string{"list", "-Hp", "-o", "name,size,alloc,free,frag,cap,health"}

// zpoolLookPath is a seam so tests control whether zpool is "installed".
var zpoolLookPath = exec.LookPath

func zpoolInstalled() bool {
	_, err := zpoolLookPath("zpool")
	return err == nil
}

func zNum(s string) uint64 {
	n, err := strconv.ParseUint(strings.TrimSuffix(s, "%"), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// parseZpoolList parses `zpool list -Hp -o name,size,alloc,free,frag,cap,health`; "-" columns read as 0.
func parseZpoolList(s string) []ZPool {
	var out []ZPool
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) != 7 || !validZHealth(f[6]) {
			continue
		}
		out = append(out, ZPool{
			Name: f[0], Size: zNum(f[1]), Alloc: zNum(f[2]), Free: zNum(f[3]),
			FragPct: int(zNum(f[4])), CapPct: int(zNum(f[5])), Health: f[6],
		})
	}
	return out
}

func validZHealth(h string) bool {
	for _, r := range h {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return h != ""
}

// parseZpoolStatus parses `zpool status -p` into per-pool status keyed by pool name.
func parseZpoolStatus(s string) map[string]ZStatus {
	out := map[string]ZStatus{}
	var pool string
	var inConfig bool
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "pool:"):
			pool = strings.TrimSpace(strings.TrimPrefix(line, "pool:"))
			inConfig = false
			if pool != "" {
				out[pool] = ZStatus{}
			}
		case pool == "":
		case strings.HasPrefix(line, "state:"):
			z := out[pool]
			z.State = strings.TrimSpace(strings.TrimPrefix(line, "state:"))
			out[pool] = z
		case strings.HasPrefix(line, "scan:"):
			z := out[pool]
			z.ScanLine = strings.TrimSpace(strings.TrimPrefix(line, "scan:"))
			z.LastScrubUnix = scrubFinishedUnix(z.ScanLine)
			out[pool] = z
		case strings.HasPrefix(line, "errors:"):
			z := out[pool]
			z.Errors = strings.TrimSpace(strings.TrimPrefix(line, "errors:"))
			out[pool] = z
			inConfig = false
		case strings.HasPrefix(line, "config:"):
			inConfig = true
		case inConfig:
			f := strings.Fields(line)
			if len(f) < 5 {
				continue
			}
			r, errR := strconv.ParseUint(f[2], 10, 64)
			w, errW := strconv.ParseUint(f[3], 10, 64)
			c, errC := strconv.ParseUint(f[4], 10, 64)
			if errR != nil || errW != nil || errC != nil {
				continue
			}
			z := out[pool]
			z.ReadErr, z.WriteErr, z.CksumErr = max(z.ReadErr, r), max(z.WriteErr, w), max(z.CksumErr, c)
			out[pool] = z
		}
	}
	return out
}

// scrubFinishedUnix returns when a completed scrub finished, or 0 for anything else.
func scrubFinishedUnix(scan string) int64 {
	if !strings.HasPrefix(scan, "scrub repaired") {
		return 0
	}
	i := strings.LastIndex(scan, " on ")
	if i < 0 {
		return 0
	}
	ts := strings.Join(strings.Fields(scan[i+4:]), " ")
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", ts, time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// collectZFS lists pools and, best effort, their scrub status.
func collectZFS(x Exec) ([]ZPool, map[string]ZStatus, error) {
	out, err := x.Run("zpool", zpoolListArgs...)
	if err != nil {
		return nil, nil, err
	}
	pools := parseZpoolList(string(out))
	var st map[string]ZStatus
	if len(pools) > 0 {
		if so, serr := x.Run("zpool", "status", "-p"); serr == nil {
			st = parseZpoolStatus(string(so))
		}
	}
	return pools, st, nil
}

// zfsMetricSet converts a Snapshot's ZFS pools into capacity series.
func zfsMetricSet(s Snapshot) MetricSet {
	ms := make(MetricSet, len(s.ZFSPools)*3)
	for _, p := range s.ZFSPools {
		ms["zfs:"+p.Name+":cap_pct"] = float64(p.CapPct)
		ms["zfs:"+p.Name+":frag_pct"] = float64(p.FragPct)
		ms["zfs:"+p.Name+":alloc_bytes"] = float64(p.Alloc)
	}
	return ms
}

const (
	zfsScrubSuffix = ":scrub"
	zfsCapSuffix   = ":cap"
	zfsErrSuffix   = ":errors"
)

// zfsPoolOfKey maps any zfs check key back to its pool name.
func zfsPoolOfKey(key string) string {
	k := strings.TrimPrefix(key, "zfs:")
	k = strings.TrimSuffix(k, zfsScrubSuffix)
	k = strings.TrimSuffix(k, zfsErrSuffix)
	return strings.TrimSuffix(k, zfsCapSuffix)
}

// zfsGate reads collect.zfs: on is the explicit value, auto means "if zpool is installed".
func zfsGate(c *config.Config) (on, auto bool) {
	if c == nil {
		return false, true
	}
	return c.ZFSSetting()
}

func snapHasPool(s Snapshot, pool string) bool {
	for _, p := range s.ZFSPools {
		if p.Name == pool {
			return true
		}
	}
	return false
}

// buildZFSChecks emits the health, capacity and scrub-age checks for every pool.
func buildZFSChecks(snap Snapshot, c *config.Config, interval int) []Check {
	var checks []Check
	now := snap.TS
	if now == 0 {
		now = time.Now().Unix()
	}
	maxDays := 35
	capThr := 0.0
	if c != nil {
		maxDays = c.ZFSScrubMaxDaysN()
		capThr = c.Thresholds.DiskPct
	}
	for _, p := range snap.ZFSPools {
		key := "zfs:" + p.Name
		if c != nil && !c.TargetEnabled(key) {
			continue
		}
		checks = append(checks, binaryCheck(key, p.Health != "ONLINE",
			fmt.Sprintf("ZFS pool %s is %s", p.Name, p.Health),
			fmt.Sprintf("ZFS pool %s is ONLINE", p.Name), interval))
		if capThr > 0 {
			thr := capThr
			if o, ok := c.TargetThreshold(key + zfsCapSuffix); ok {
				thr = o
			}
			checks = append(checks, Check{Key: key + zfsCapSuffix, Value: float64(p.CapPct), Threshold: thr,
				HasThreshold: true, Critical: true, Interval: interval,
				FireMsg:    fmt.Sprintf("ZFS pool %s is %d%% full", p.Name, p.CapPct),
				RecoverMsg: fmt.Sprintf("ZFS pool %s capacity back to %d%%", p.Name, p.CapPct)})
		}
		if st, ok := snap.ZFSStatus[p.Name]; ok && st.Errors != "" {
			bad := st.Errors != "No known data errors"
			checks = append(checks, binaryCheck(key+zfsErrSuffix, bad, zfsErrMsg(p.Name, st.Errors),
				fmt.Sprintf("ZFS pool %s has no known data errors", p.Name), interval))
		}
		if st, ok := snap.ZFSStatus[p.Name]; ok && st.LastScrubUnix > 0 {
			days := float64(now-st.LastScrubUnix) / 86400
			checks = append(checks, Check{Key: key + zfsScrubSuffix, Value: days, Threshold: float64(maxDays),
				HasThreshold: true, Interval: interval,
				FireMsg:    fmt.Sprintf("ZFS pool %s was last scrubbed %d days ago (limit %d)", p.Name, int(days), maxDays),
				RecoverMsg: fmt.Sprintf("ZFS pool %s was scrubbed recently", p.Name)})
		}
	}
	return checks
}

func zfsErrMsg(pool, errors string) string {
	f := strings.Fields(errors)
	if len(f) >= 3 && f[1] == "data" {
		if _, err := strconv.ParseUint(f[0], 10, 64); err == nil {
			return fmt.Sprintf("ZFS pool %s has %s data errors", pool, f[0])
		}
	}
	return fmt.Sprintf("ZFS pool %s reports: %s", pool, errors)
}
