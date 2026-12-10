package protocol

// SelfNodeID is the node id a caller uses to mean "this daemon", in FleetProvider.Node and
// the control-socket request.Node field. resolveNode treats it the same as "".
const SelfNodeID = "self"

// SeriesPoint is one time-series sample: TS is Unix seconds, Min/Avg/Max are the same value
// for a raw point, or a real rollup for a downsampled one.
type SeriesPoint struct {
	TS  int64   `json:"ts"`
	Min float64 `json:"min"`
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

// DashboardView is core's projection of the daemon's live Snapshot: the fields the
// dashboard template and the /events SSE stream need, with no trinetra import.
type DashboardView struct {
	// TS is the Unix-seconds timestamp the sampler stamped on the snapshot; it shows
	// how stale the view is.
	TS int64 `json:"ts"`
	// Online is the last-observed internet-reachability check.
	Online bool `json:"online"`

	// CPU/MemPct/SwapPct/Load1/5/15/TempC mirror Snapshot's identically
	// named fields; TempC is 0 when no thermal sensor was found.
	CPU     float64 `json:"cpu"`
	MemPct  float64 `json:"mem_pct"`
	SwapPct float64 `json:"swap_pct"`
	Load1   float64 `json:"load1"`
	Load5   float64 `json:"load5"`
	Load15  float64 `json:"load15"`
	TempC   float64 `json:"temp_c"`
	// Cores is runtime.NumCPU() on the daemon's host, filled by the adapter, for the
	// CPU tile subtext.
	Cores int `json:"cores"`

	// Processes is the live process-table overview (Snapshot.Processes),
	// zero-valued whenever collect.processes is disabled.
	Processes ProcessCounts `json:"processes"`

	// ContainersRunning/ContainersTotal summarize Snapshot.Containers (name
	// -> state) for the dashboard's summary count tile.
	ContainersRunning int `json:"containers_running"`
	ContainersTotal   int `json:"containers_total"`
	// TopCPUContainers/TopMemContainers are Snapshot.ContainerStats sorted desc by CPU%/MemMiB
	// and capped to dashboardTopN.
	TopCPUContainers []ContainerView `json:"top_cpu_containers,omitempty"`
	TopMemContainers []ContainerView `json:"top_mem_containers,omitempty"`

	// UnitsFailed/UnitsTotal summarize Snapshot.FailedUnits (always collected) and
	// Snapshot.Units (only with collect.services; UnitsTotal is 0 otherwise).
	UnitsFailed int `json:"units_failed"`
	UnitsTotal  int `json:"units_total"`

	// Disks is Snapshot.Disks (+ DiskDetail where present) merged into one
	// row per mount, sorted by mount path, for the filesystems table.
	Disks []DiskView `json:"disks,omitempty"`
	// DisksCritical is how many of Disks are at/above DiskCriticalPct, for
	// the summary count tile.
	DisksCritical int `json:"disks_critical"`

	// NetIfaces is Snapshot.NetRates sorted by interface name; NetRxBps/ NetTxBps are its
	// sums, for the network tile/chart.
	NetIfaces []NetIfaceView `json:"net_ifaces,omitempty"`
	NetRxBps  float64        `json:"net_rx_bps"`
	NetTxBps  float64        `json:"net_tx_bps"`

	// Availability is the dashboard's 24h up/down strip (ComputeAvailability).
	Availability Availability `json:"availability"`

	// DegradedCollectors lists slow-tier collectors that are failing (#110), with
	// consecutive-failure count and last error.
	DegradedCollectors []CollectorHealthView `json:"degraded_collectors,omitempty"`
}

// CollectorHealthView is one degraded slow-tier collector (#110), the DTO form of
// trinetra.CollectorStat.
type CollectorHealthView struct {
	Name            string `json:"name"`              // "docker" | "disk" | "services" | "smart"
	Fails           int    `json:"fails"`             // consecutive failed cycles
	LastError       string `json:"last_error"`        // most recent error text
	LastSuccessUnix int64  `json:"last_success_unix"` // 0 if never succeeded
}

// ProcessCounts mirrors trinetra.ProcSnapshot's aggregate counts; Top is omitted
// because the dashboard only shows counts.
type ProcessCounts struct {
	Total    int `json:"total"`
	Running  int `json:"running"`
	Sleeping int `json:"sleeping"`
	Zombie   int `json:"zombie"`
}

// ContainerView is one docker container's name/state plus (if
// collect.container_stats is enabled) its live resource usage.
type ContainerView struct {
	Name   string  `json:"name"`
	State  string  `json:"state"`
	CPUPct float64 `json:"cpu_pct"`
	MemMiB float64 `json:"mem_mib"`

	ID             string            `json:"id,omitempty"`
	Image          string            `json:"image,omitempty"`
	ImageID        string            `json:"image_id,omitempty"`
	Health         string            `json:"health,omitempty"`
	Restarts       int               `json:"restarts,omitempty"`
	StartedAt      int64             `json:"started_at,omitempty"`
	ComposeProject string            `json:"compose_project,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
}

// DiskView is one mounted filesystem's usage plus whatever DiskDetail the
// slow-tier collector found for it (device/size/free/fill projection).
type DiskView struct {
	Mount     string  `json:"mount"`
	Device    string  `json:"device"`
	UsagePct  float64 `json:"usage_pct"`
	FreeBytes uint64  `json:"free_bytes"`
	SizeBytes uint64  `json:"size_bytes"`
	// DaysToFull/DaysToFullKnown mirror trinetra.DiskDetail's linear-fill projection;
	// DaysToFullKnown false means no meaningful trend yet.
	DaysToFull      float64 `json:"days_to_full,omitempty"`
	DaysToFullKnown bool    `json:"days_to_full_known,omitempty"`
}

// NetIfaceView is one network interface's live throughput.
type NetIfaceView struct {
	Name  string  `json:"name"`
	RxBps float64 `json:"rx_bps"`
	TxBps float64 `json:"tx_bps"`
}

// AvailabilityBlock is one 15-min slot of the 24h strip, oldest-first (index
// 0 is the block starting 24h ago; the last is the block ending "now").
type AvailabilityBlock struct {
	// Down is true when at least one downtime event overlaps this block.
	Down bool `json:"down"`
	// Label is the block's start time (server-local "HH:MM"), for the strip's hover title.
	Label string `json:"label"`
}

// Availability is the dashboard's 24h strip: up/down 15-min blocks plus the header summary,
// computed from the downtime EventsSource.
type Availability struct {
	// Blocks is availabilityBlockCount 15-min blocks, oldest first.
	Blocks []AvailabilityBlock `json:"blocks"`
	// UptimePct is (window - downtime) / window * 100 from each event's exact overlap
	// with the window, not block-quantized.
	UptimePct float64 `json:"uptime_pct"`
	// Incidents is the number of downtime events overlapping the window.
	Incidents int `json:"incidents"`
	// IncidentsLabel is Incidents pluralized for the strip's header line
	// ("0 incidents", "1 incident", "2 incidents").
	IncidentsLabel string `json:"incidents_label"`
	// DowntimeStr is the total in-window downtime, human-formatted ("0m", "45m", "1h 20m").
	DowntimeStr string `json:"downtime_str"`
}

// NodeSummary is a fleet master's projection of one node (itself included,
// with Self true) for the fleet nodes list.
type NodeSummary struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Tags         []string `json:"tags,omitempty"`
	DependsOn    []string `json:"depends_on,omitempty"`
	Self         bool     `json:"self,omitempty"`
	State        string   `json:"state"`
	Version      string   `json:"version,omitempty"`
	LastSeen     int64    `json:"last_seen,omitempty"`
	RemoteAddr   string   `json:"remote_addr,omitempty"`
	Revoked      bool     `json:"revoked,omitempty"`
	CPU          float64  `json:"cpu"`
	MemPct       float64  `json:"mem_pct"`
	WorstDiskPct float64  `json:"worst_disk_pct"`
	Load1        float64  `json:"load1"`
	OutboxBytes  int64    `json:"outbox_bytes,omitempty"`
	OutboxOldest int64    `json:"outbox_oldest,omitempty"`
	OutboxGaps   int      `json:"outbox_gaps,omitempty"`
	// SkewSec is the master's filtered estimate of server_time - sent_at for this
	// node: negative means the node's clock is ahead of the master's.
	SkewSec int64 `json:"skew_sec,omitempty"`
	// DroppedOutOfOrder / DroppedCardinality count points the master's replica refused because
	// they were older than the series' last stored point.
	DroppedOutOfOrder  int64 `json:"dropped_out_of_order,omitempty"`
	DroppedDuplicate   int64 `json:"dropped_duplicate,omitempty"`
	DroppedCardinality int64 `json:"dropped_cardinality,omitempty"`
}

// AlertRecord is one alert as rendered to a consumer, covering both an active alert
// (trinetra.ActiveAlert, keyed by Key) and a historical fire/recover entry.
type AlertRecord struct {
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Source   string `json:"source"`
	Time     int64  `json:"time"`
	Acked    bool   `json:"acked"`
	// AckedAt is the Unix-seconds a manual ack was recorded; 0 for a history entry.
	AckedAt int64 `json:"acked_at,omitempty"`
	// Title is the alert-log AlertEvent's Title; empty for an active alert.
	Title string `json:"title,omitempty"`
	// Delivered is true when a history entry's dispatch reached at least one channel (a
	// Delivery record with OK true); false if every attempt failed, none was recorded.
	Delivered bool `json:"delivered,omitempty"`
	// DeliveredTo names the channels that accepted a history entry's dispatch, in record
	// order, so a consumer can show which channels were reached.
	DeliveredTo []string `json:"delivered_to,omitempty"`
}
