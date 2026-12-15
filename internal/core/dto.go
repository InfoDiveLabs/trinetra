package core

import "fmt"

// Resolution selects the granularity a Series query is served at: raw
// per-sample points, or the coarser 1-minute rollups.
type Resolution int

const (
	ResRaw Resolution = iota
	Res1m
	// ResAuto lets the implementation pick the resolution, via trinetra.PickResolution.
	ResAuto
)

// DownEventView is one downtime event as rendered to a consumer: Type says what went down
// (e.g. "net_down"), Start/End are Unix seconds (End is 0 while open).
type DownEventView struct {
	Type        string `json:"type"`
	Start       int64  `json:"start"`
	End         int64  `json:"end"`
	DurationSec int64  `json:"duration_sec"`
}

// dashboardTopN bounds TopCPUContainers/TopMemContainers.
const dashboardTopN = 4

// DiskCriticalPct is the usage percentage at/above which a mount counts toward
// DashboardView.DisksCritical and renders as "crit".
const DiskCriticalPct = 90.0

// DiskWarnPct is the warn-level counterpart to DiskCriticalPct, also display-only.
const DiskWarnPct = 70.0

// MonitoringView is core's projection of the live Snapshot for the /monitoring page
// (Containers/Units/Processes/Filesystems tables), with no trinetra import.
type MonitoringView struct {
	// Containers is every container in the daemon's state listing, each merged with
	// its docker-stats row when present (see MonitoringContainerView.HasStats).
	Containers []MonitoringContainerView `json:"containers,omitempty"`

	// FailedUnits is the systemd units in a failed state.
	FailedUnits []string `json:"failed_units,omitempty"`
	// Units is the full systemd unit inventory, populated only when UnitsEnabled; the
	// page shows a "collector disabled" note otherwise rather than an empty table.
	Units []MonitoringUnitView `json:"units,omitempty"`
	// UnitsEnabled mirrors config.Config.ServicesEnabled() (collect.services).
	UnitsEnabled bool `json:"units_enabled"`

	// ContainerStatsEnabled mirrors config.Config.ContainerStatsEnabled
	// (collect.container_stats); false means no docker:<name>:cpu/mem series are stored.
	ContainerStatsEnabled bool `json:"container_stats_enabled"`

	// Processes is the top-N process list, populated only when ProcessesEnabled.
	Processes []MonitoringProcessView `json:"processes,omitempty"`
	// ProcessesEnabled mirrors config.Config.ProcessesEnabled() (collect.processes).
	ProcessesEnabled bool `json:"processes_enabled"`
	// ProcessesTotal is the full process-table count behind the "Top by CPU · N
	// total" note; 0 when ProcessesEnabled is false.
	ProcessesTotal int `json:"processes_total"`

	// Disks is every mounted filesystem merged with its DiskDetail when present.
	Disks []MonitoringDiskView `json:"disks,omitempty"`
}

// MonitoringContainerView is one container row. cpu%/mem/net are meaningful only when
// HasStats is true.
type MonitoringContainerView struct {
	Name     string  `json:"name"`
	State    string  `json:"state"`
	CPUPct   float64 `json:"cpu_pct,omitempty"`
	MemMiB   float64 `json:"mem_mib,omitempty"`
	NetRxMB  float64 `json:"net_rx_mb,omitempty"`
	NetTxMB  float64 `json:"net_tx_mb,omitempty"`
	HasStats bool    `json:"has_stats"`
	// Paused is true when the container's docker:<name> target is disabled in config.
	Paused bool `json:"paused,omitempty"`
}

// MonitoringUnitView is one systemd unit row from the full inventory
// (only populated when MonitoringView.UnitsEnabled).
type MonitoringUnitView struct {
	Name        string `json:"name"`
	Load        string `json:"load"`
	Active      string `json:"active"`
	Sub         string `json:"sub"`
	Description string `json:"description"`
}

// MonitoringProcessView is one top-N process row (only populated when
// MonitoringView.ProcessesEnabled).
type MonitoringProcessView struct {
	PID     int     `json:"pid"`
	Name    string  `json:"name"`
	State   string  `json:"state"`
	CPUPct  float64 `json:"cpu_pct"`
	MemMiB  float64 `json:"mem_mib"`
	Threads int     `json:"threads"`
	// StartTicks is /proc/<pid>/stat field 22; with PID it identifies a process across PID reuse.
	StartTicks uint64 `json:"start_ticks,omitempty"`
}

// RowKey is the stable row identity: PID plus start time, never the name.
func (p MonitoringProcessView) RowKey() string {
	return fmt.Sprintf("%d:%d", p.PID, p.StartTicks)
}

// MonitoringDiskView is one mounted filesystem's full detail, a superset of
// DiskView adding FSType/InodePct.
type MonitoringDiskView struct {
	Mount     string  `json:"mount"`
	Device    string  `json:"device"`
	FSType    string  `json:"fs_type"`
	UsagePct  float64 `json:"usage_pct"`
	InodePct  float64 `json:"inode_pct"`
	FreeBytes uint64  `json:"free_bytes"`
	SizeBytes uint64  `json:"size_bytes"`
	// DaysToFull/DaysToFullKnown mirror DiskView's fields.
	DaysToFull      float64 `json:"days_to_full,omitempty"`
	DaysToFullKnown bool    `json:"days_to_full_known,omitempty"`
}

// DisksWarnCritCount is how many of v.Disks are at/above DiskWarnPct, shared with
// internal/web's monitoringStatus.
func (v MonitoringView) DisksWarnCritCount() int {
	n := 0
	for _, d := range v.Disks {
		if d.UsagePct >= DiskWarnPct {
			n++
		}
	}
	return n
}

// TargetView is one monitorable target as core.API.MonitorTargets reports it, mirroring
// trinetra.Target's exported fields so core need not import internal/trinetra.
type TargetView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Display   string `json:"display"`
	Available bool   `json:"available"`
}

// DoctorReport is core's projection of `trinetra doctor`'s output (cmdDoctor): docker
// reachability, smartctl availability, discovered thermal zones and targets.
type DoctorReport struct {
	// DockerAccess mirrors cmdDoctor's "docker: available=%v method=%s" line.
	DockerAccess      string `json:"docker_access"`
	SmartctlAvailable bool   `json:"smartctl_available"`
	// ZpoolAvailable is true when zpool is on PATH; ZFSCollect is the collect.zfs setting
	// ("auto", "true" or "false").
	ZpoolAvailable    bool   `json:"zpool_available"`
	ZFSCollect        string `json:"zfs_collect,omitempty"`
	ThermalZones      int    `json:"thermal_zones"`
	TargetsDiscovered int    `json:"targets_discovered"`

	// ContainerStatsOn/NetThroughputOn/ServicesOn/ProcessesOn/SmartAttrsOn mirror
	// the config.Config *Enabled() methods, one per opt-in collector.
	ContainerStatsOn bool `json:"container_stats_on"`
	NetThroughputOn  bool `json:"net_throughput_on"`
	ServicesOn       bool `json:"services_on"`
	ProcessesOn      bool `json:"processes_on"`
	SmartAttrsOn     bool `json:"smart_attrs_on"`

	// StoreStats mirrors collectorSummary's "time-series: N series, X.X MB on disk
	// (raw+1m)" line, or "time-series: unavailable" when the store failed to open.
	StoreStats string `json:"store_stats"`
	// StoreWarning is a non-empty guardrail message when the series count is abnormally high
	// (#112), e.g. dead Swarm-task series accumulating faster than retention reaps them.
	StoreWarning string `json:"store_warning,omitempty"`

	// Isolation is the tier plugins run under on this host; IsolationNotes lists why stronger tiers were skipped and how to fix it.
	Isolation      string   `json:"isolation,omitempty"`
	IsolationNotes []string `json:"isolation_notes,omitempty"`
	// PluginPing is how the daemon sends plugin pings: "datagram", "raw (root)" or why it cannot.
	PluginPing string `json:"plugin_ping,omitempty"`
	// PluginLogRoots lists the directories logs.files may read and whether the tier-1 unit hides them from plugins.
	PluginLogRoots string `json:"plugin_log_roots,omitempty"`
	// PluginControl lists the plugin control policy line and any plugin granted above the current cap.
	PluginControl []string `json:"plugin_control,omitempty"`
	// OwnContainer is the container the daemon runs in, as plugin container control sees it; OwnContainerNote is why it is unknown.
	OwnContainer     string `json:"own_container,omitempty"`
	OwnContainerNote string `json:"own_container_note,omitempty"`
	// PluginUnisolated warns that plugins run unisolated as the daemon's user, and what that user reaches.
	PluginUnisolated string `json:"plugin_unisolated,omitempty"`
	// PluginDocker says, per plugin Docker path (read, control, prune, compose), whether its Docker commands may run.
	PluginDocker []string `json:"plugin_docker,omitempty"`
	// ComposePlugin is whether the Docker Compose plugin is installed.
	ComposePlugin string `json:"compose_plugin,omitempty"`
	// PluginAuditLog is the plugin audit log's size and rotated file count.
	PluginAuditLog string `json:"plugin_audit_log,omitempty"`
	// Errors is the error journal's count over the last 24 h and its crash reports; ErrorsNotes are its size and any fix hints.
	Errors      string   `json:"errors,omitempty"`
	ErrorsNotes []string `json:"errors_notes,omitempty"`
}

// Event is one live daemon event pushed to a core.API.Subscribe stream.
type Event struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Source   string `json:"source"`
	Title    string `json:"title"`
	Time     int64  `json:"time"`
}

// LogLine is one line of a FollowContainerLogs stream. Dropped, when non-zero, is the number
// of lines discarded immediately before this one because the consumer fell behind.
type LogLine struct {
	Text    string `json:"text"`
	Dropped int    `json:"dropped,omitempty"`
}

// HostInfoView is the static host hardware/OS inventory (#100): RAM, CPU model and
// core/thread split, kernel and OS, per-disk hardware.
type HostInfoView struct {
	Hostname      string          `json:"hostname"`
	Kernel        string          `json:"kernel"`
	OS            string          `json:"os"`
	CPUModel      string          `json:"cpu_model"`
	CPUSockets    int             `json:"cpu_sockets,omitempty"` // physical packages
	CPUCores      int             `json:"cpu_cores"`             // physical
	CPUThreads    int             `json:"cpu_threads"`           // logical
	CPUBaseMHz    float64         `json:"cpu_base_mhz,omitempty"`
	MemTotalBytes uint64          `json:"mem_total_bytes"`
	BootTime      int64           `json:"boot_time"`
	UptimeSec     int64           `json:"uptime_sec"`
	LocalIP       string          `json:"local_ip,omitempty"`
	PublicIP      string          `json:"public_ip,omitempty"`
	Disks         []HostDiskView  `json:"disks,omitempty"`
	ZFSPools      []HostZPoolView `json:"zfs_pools,omitempty"`
}

// HostZPoolView is one ZFS pool on the host page. LastScrubUnix is 0 when the pool has never
// completed a scrub; Scrubbing is true while a scrub or resilver runs.
type HostZPoolView struct {
	Name          string `json:"name"`
	Health        string `json:"health"`
	SizeBytes     uint64 `json:"size_bytes"`
	AllocBytes    uint64 `json:"alloc_bytes"`
	FreeBytes     uint64 `json:"free_bytes"`
	CapPct        int    `json:"cap_pct"`
	FragPct       int    `json:"frag_pct"`
	LastScrubUnix int64  `json:"last_scrub_unix,omitempty"`
	Scrubbing     bool   `json:"scrubbing,omitempty"`
	Errors        string `json:"errors,omitempty"`
}

// UpdateStatusView is core's projection of a host's self-update posture.
type UpdateStatusView struct {
	Running    string             `json:"running"`
	Channel    string             `json:"channel"`
	Floor      string             `json:"floor"`
	Available  string             `json:"available"`
	Previous   string             `json:"previous"`
	Source     string             `json:"source"`
	Pending    *UpdatePendingView `json:"pending,omitempty"`
	Last       *UpdateResultView  `json:"last,omitempty"`
	KeysLoaded bool               `json:"keys_loaded"`
	LastCheck  int64              `json:"last_check,omitempty"` // unix seconds of the last successful channel check; 0 = never
	// LastCheckError is why the latest channel check failed to verify a pointer, cleared once
	// one verifies.
	LastCheckError string `json:"last_check_error,omitempty"`
	InProgress     bool   `json:"in_progress"`
	LastError      string `json:"last_error,omitempty"`
}

// UpdatePendingView is core's projection of update.Pending: an update staged and awaiting
// its health-guard deadline.
type UpdatePendingView struct {
	Version  string `json:"version"`
	From     string `json:"from"`
	Deadline int64  `json:"deadline"`
	Rollback bool   `json:"rollback"`
	// RestoreFailed mirrors update.Pending.RestoreFailed: set once the guard's health-gate
	// rollback itself failed to restore the previous build, so this Pending is being kept.
	RestoreFailed string `json:"restore_failed,omitempty"`
}

// UpdateResultView is core's projection of update.Result: the outcome of the most recently
// confirmed or rolled-back update attempt.
type UpdateResultView struct {
	Version string `json:"version"`
	From    string `json:"from"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	At      int64  `json:"at"`
}

// HostDiskView is one physical/block disk backing a mounted filesystem.
type HostDiskView struct {
	Device     string `json:"device"`
	Model      string `json:"model,omitempty"`
	Rotational bool   `json:"rotational"`
	SizeBytes  uint64 `json:"size_bytes"`
	FSType     string `json:"fstype,omitempty"`
	Mount      string `json:"mount"`
}
