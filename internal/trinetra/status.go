package trinetra

import (
	"fmt"
	"sort"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

// maxFailureDetailItems bounds every "only failures" detail list rendered by renderStatus
// (failing disks, down containers, failed units, FAILED SMART devices).
const maxFailureDetailItems = 10

// severity classifies val against a graduated warn/crit pair: crit if val >= critAt, warn
// if val >= warnAt (a softer threshold below critAt).
func severity(val, warnAt, critAt float64) (warn, crit bool) {
	if critAt <= 0 {
		return false, false
	}
	if val >= critAt {
		return true, true
	}
	if warnAt > 0 && val >= warnAt {
		return true, false
	}
	return false, false
}

// pctSeverity is severity for the common case of a single crit threshold (as
// config.Thresholds stores): warn kicks in at 90% of crit.
func pctSeverity(val, critAt float64) (warn, crit bool) {
	return severity(val, critAt*0.9, critAt)
}

func markStr(warn, crit bool) string {
	switch {
	case crit:
		return "❌"
	case warn:
		return "⚠️"
	default:
		return "✅"
	}
}

// capList bounds items to max entries, appending a "+N more" summary of the rest instead of
// silently truncating.
func capList(items []string, max int) []string {
	if len(items) <= max {
		return items
	}
	out := make([]string, 0, max+1)
	out = append(out, items[:max]...)
	out = append(out, fmt.Sprintf("+%d more", len(items)-max))
	return out
}

// diskFailure is one non-ok mount for renderStatus's only-failures detail
// list: mount name, usage%, and whether it's crit (vs merely warn).
type diskFailure struct {
	mount string
	pct   float64
	crit  bool
}

// diskSeverityCounts classifies every mount in s.Disks against its configured threshold (a
// per-target override via c.TargetThreshold, or the global c.Thresholds.DiskPct).
func diskSeverityCounts(s Snapshot, c *config.Config) (ok, warn, crit int, failures []diskFailure) {
	mounts := make([]string, 0, len(s.Disks))
	for m := range s.Disks {
		mounts = append(mounts, m)
	}
	sort.Strings(mounts) // stable iteration order before the by-severity sort below
	for _, m := range mounts {
		pct := s.Disks[m]
		threshold := c.Thresholds.DiskPct
		if o, hasO := c.TargetThreshold("disk:" + m); hasO {
			threshold = o
		}
		w, cr := pctSeverity(pct, threshold)
		switch {
		case cr:
			crit++
			failures = append(failures, diskFailure{m, pct, true})
		case w:
			warn++
			failures = append(failures, diskFailure{m, pct, false})
		default:
			ok++
		}
	}
	sort.SliceStable(failures, func(i, j int) bool { return failures[i].pct > failures[j].pct })
	return
}

// dockerSummary counts running vs total containers and lists (name-sorted) the non-running
// ones, for renderStatus's docker summary + only-failures detail.
func dockerSummary(cs map[string]string) (running, total int, down []string) {
	names := make([]string, 0, len(cs))
	for n := range cs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		total++
		if cs[n] == "running" {
			running++
		} else {
			down = append(down, n)
		}
	}
	return
}

// smartSummary counts PASSED vs FAILED SMART devices and lists (device- sorted) the FAILED
// ones, for renderStatus's smart summary + only-failures detail.
func smartSummary(h map[string]string) (ok int, failed []string) {
	devs := make([]string, 0, len(h))
	for d := range h {
		devs = append(devs, d)
	}
	sort.Strings(devs)
	for _, d := range devs {
		if h[d] == "FAILED" {
			failed = append(failed, d)
		} else {
			ok++
		}
	}
	return
}

// humanBytes formats a byte count as a short human-readable size (e.g.
// "1.5GiB"), for renderDisks' free-space column.
func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// DiskDetail is the live per-mount filesystem detail beyond the usage percentage in
// Snapshot.Disks: device path, filesystem type, inode usage, free/total bytes.
type DiskDetail struct {
	Device, FsType       string
	UsagePct, InodePct   float64
	FreeBytes, SizeBytes uint64
	// DaysToFull/DaysToFullKnown are a linear-projection estimate of how many days remain
	// until the mount reaches 100% used.
	DaysToFull      float64
	DaysToFullKnown bool
}

// SmartAttr is a device's parsed `smartctl -A` attributes: temperature, wear/life-remaining
// percentage, and reallocated-sector count.
type SmartAttr struct {
	TempC          int
	WearPct        int
	ReallocSectors int
}

type Snapshot struct {
	TS      int64              `json:"ts"`
	CPU     float64            `json:"cpu"`
	MemPct  float64            `json:"mem_pct"`
	SwapPct float64            `json:"swap_pct"`
	Load1   float64            `json:"load1"`
	Load5   float64            `json:"load5"`
	Load15  float64            `json:"load15"`
	TempC   float64            `json:"temp_c"`
	Disks   map[string]float64 `json:"disks"`
	Online  bool               `json:"online"`
	// SlowStale is set when the slow-collector goroutine missed its deadline and the slow-tier
	// fields on this snapshot are the last-good values, not freshly collected this cycle.
	SlowStale    bool              `json:"slow_stale,omitempty"`
	DockerAccess string            `json:"docker_access"`
	Containers   map[string]string `json:"containers,omitempty"`   // name -> state (e.g. "running","exited")
	FailedUnits  []string          `json:"failed_units,omitempty"` // systemctl --failed unit names
	SmartHealth  map[string]string `json:"smart_health,omitempty"` // device -> "PASSED"|"FAILED"|"UNKNOWN"
	// DiskDetail is the live per-mount device/fstype/inode%/size detail (see the DiskDetail
	// type doc comment above), keyed by mount.
	DiskDetail map[string]DiskDetail `json:"disk_detail,omitempty"`
	// SmartAttrs is the live per-device SMART attribute detail (temperature, wear%,
	// reallocated sectors; see the SmartAttr type doc comment above), keyed by device path.
	SmartAttrs map[string]SmartAttr `json:"smart_attrs,omitempty"`
	// ZFSPools and ZFSStatus are the live ZFS pool list and per-pool scrub/error status.
	ZFSPools  []ZPool            `json:"zfs_pools,omitempty"`
	ZFSStatus map[string]ZStatus `json:"zfs_status,omitempty"`
	// ContainerStats is the live per-container cpu%/mem/net snapshot from `docker stats
	// --no-stream` (opt-in via collect.container_stats, slow-tier only).
	ContainerStats map[string]ContainerStat `json:"container_stats,omitempty"`
	// NetRates is the live per-interface network throughput (bytes/sec), computed by
	// NetRateCalc from consecutive /proc/net/dev samples.
	NetRates map[string]IfaceRate `json:"net_rates,omitempty"`
	// Units is the live, full systemd service-unit inventory (opt-in via collect.services,
	// slow-tier only, see daemon.go collectSlow and discover.go listUnits/parseUnits).
	Units []UnitInfo `json:"units,omitempty"`
	// Processes is the live process-table overview (counts + top-N by CPU/mem), computed by
	// collectProcesses.
	Processes ProcSnapshot `json:"processes,omitempty"`
	// CollectorErrors is the set of slow-tier collectors that were ATTEMPTED this cycle but
	// failed (key -> error text), e.g. "docker"/"disk"/ "services"/"smart" (#110).
	CollectorErrors map[string]string `json:"collector_errors,omitempty"`
	// CollectorHealth is the rolling per-collector health (#110): consecutive failure count,
	// last-success time, and last error.
	CollectorHealth map[string]CollectorStat `json:"collector_health,omitempty"`
	// collectorsAttempted is the set of slow-tier collectors collectSlow actually ran this
	// cycle (#110).
	collectorsAttempted map[string]bool
}

// renderStatus is the status view without history, alerts or mute context (the boot report).
func renderStatus(s Snapshot, c *config.Config) string {
	return viewCtx{Snap: s, Cfg: c}.status()
}
