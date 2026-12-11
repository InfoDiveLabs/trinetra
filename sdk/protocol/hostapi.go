package protocol

import (
	"encoding/json"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// plugin -> core methods, served on the plugin host socket.
const (
	MethodHello         = "Plugin.Hello"
	MethodGetConfig     = "Plugin.GetConfig"
	MethodWatchConfig   = "Plugin.WatchConfig"
	MethodReportStatus  = "Plugin.ReportStatus"
	MethodLog           = "Plugin.Log"
	MethodPublishSeries = "Plugin.PublishSeries"
	MethodRaiseAlert    = "Plugin.RaiseAlert"
	MethodResolveAlert  = "Plugin.ResolveAlert"
	MethodSnapshot      = "Plugin.Snapshot"
	MethodSeries        = "Plugin.Series"
	MethodActiveAlerts  = "Plugin.ActiveAlerts"
	MethodContainers    = "Plugin.Containers"
	MethodContainerLogs = "Plugin.ContainerLogs"
	MethodFleetNodes    = "Plugin.FleetNodes"
	MethodAlertHistory  = "Plugin.AlertHistory"
	MethodNotify        = "Plugin.Notify"

	MethodCapSeries      = "Plugin.CapSeries"
	MethodCallCapability = "Plugin.CallCapability"
	MethodPing           = "Plugin.Ping"
	MethodLogFiles       = "Plugin.LogFiles"
	MethodReadLogFile    = "Plugin.ReadLogFile"
	MethodProbe          = "Plugin.Probe"
	MethodJobStatus      = "Plugin.JobStatus"

	MethodContainerAction = "Plugin.ContainerAction"
	MethodDockerPrune     = "Plugin.DockerPrune"
	MethodComposeUpdate   = "Plugin.ComposeUpdate"
)

// MethodPermissions maps every Plugin.* method to the permissions it requires (all must be granted).
var MethodPermissions = map[string][]manifest.Permission{
	MethodHello: nil, MethodGetConfig: nil, MethodWatchConfig: nil, MethodReportStatus: nil, MethodLog: nil,
	MethodPublishSeries:  {manifest.PermMetricsPublish},
	MethodRaiseAlert:     {manifest.PermAlertsRaise},
	MethodResolveAlert:   {manifest.PermAlertsRaise},
	MethodSnapshot:       {manifest.PermMetricsRead},
	MethodSeries:         {manifest.PermMetricsRead},
	MethodActiveAlerts:   {manifest.PermAlertsRead},
	MethodContainers:     {manifest.PermDockerRead},
	MethodContainerLogs:  {manifest.PermDockerRead, manifest.PermLogsRead},
	MethodFleetNodes:     {manifest.PermFleetRead},
	MethodAlertHistory:   {manifest.PermAlertsRead},
	MethodNotify:         {manifest.PermNotifySend},
	MethodCapSeries:      nil,
	MethodCallCapability: nil,
	MethodPing:           {manifest.PermNetICMP},
	MethodLogFiles:       {manifest.PermLogsFiles},
	MethodReadLogFile:    {manifest.PermLogsFiles},
	MethodProbe:          nil,
	MethodJobStatus:      nil,

	MethodContainerAction: {manifest.PermDockerControl},
	MethodDockerPrune:     {manifest.PermDockerPrune},
	MethodComposeUpdate:   {manifest.PermDockerUpdate},

	MethodReportError: nil,
	MethodErrors:      {manifest.PermErrorsRead},
	MethodError:       {manifest.PermErrorsRead},
}

// AllowedMethods returns the Plugin.* methods whose required permissions are all in granted.
func AllowedMethods(granted []manifest.Permission) map[string]bool {
	have := map[manifest.Permission]bool{}
	for _, p := range granted {
		have[p] = true
	}
	out := map[string]bool{}
	for m, need := range MethodPermissions {
		ok := true
		for _, p := range need {
			ok = ok && have[p]
		}
		if ok {
			out[m] = true
		}
	}
	return out
}

// core -> plugin calls, served by the plugin on $TRINETRA_PLUGIN_SOCKET.
const (
	CallRenderSlot     = "RenderSlot"
	CallRenderRows     = "RenderRows"
	CallInvokeAction   = "InvokeAction"
	CallValidateConfig = "ValidateConfig"
	CallOnEvent        = "OnEvent"
	CallDeliver        = "Plugin.Deliver"
	CallServe          = "Plugin.Serve"
)

const (
	RenderSlotTimeout        = 2 * time.Second
	RenderRowsTimeout        = 1 * time.Second
	InvokeActionTimeout      = 10 * time.Second
	ValidateConfigTimeout    = 2 * time.Second
	OnEventTimeout           = 1 * time.Second
	DeliverTimeout           = 10 * time.Second
	MaxDeliverBody           = 16 << 10
	MaxInflightCalls         = 4
	EventQueueSize           = 64
	DefaultSeriesCap         = 200
	FleetPluginSeriesBudget  = 1000
	MaxPublishPerCall        = 1000
	MaxActiveAlertsPerPlugin = 200
	DefaultAlertHistory      = 500
	MaxAlertHistory          = 1000
	NotifyPerHour            = 6
	MaxNotifyTitleRunes      = 200
	MaxNotifyBody            = 16 << 10
	LogRatePerSec            = 10
	LogBurst                 = 50
	RecentLogLines           = 50

	CapCallTimeout    = 10 * time.Second
	MaxCapPayload     = 256 << 10
	CapCallsPerMinute = 120
	MaxCapInflight    = 4
	MaxServeInflight  = 8
	MaxCapSeries      = 500

	TicketTTL               = 10 * time.Second
	ActionsPerMinute        = 30
	MaxActionInflight       = 2
	UnattendedPerTargetHour = 6
	MaxLiveTickets          = 64
	RefusedAuditPerMinute   = 60

	MaxPingCount         = 5
	MinPingTimeout       = 100 * time.Millisecond
	MaxPingTimeout       = 5 * time.Second
	MaxPingTotal         = 10 * time.Second
	PingInterval         = 200 * time.Millisecond
	PingEchoesPerMinute  = 600
	PingLookupsPerMinute = 60
	MaxPingInflight      = 8
	MaxProviderError     = 512

	DefaultLogRead    = 64 << 10
	MaxLogRead        = 256 << 10
	MaxLogFilesListed = 256
	LogBytesPerMinute = 64 << 20
	LogCallsPerMinute = 600
	MaxLogInflight    = 2
)

const (
	DefaultProbeOutput  = 64 << 10
	MaxProbeOutput      = 1 << 20
	ProbeCallsPerMinute = 60
	MaxProbeInflight    = 2
	MaxProbeTimeout     = 20 * time.Second
)

// ProbeRequest runs the compiled-in read-only probe Name; Instance picks one of the listed instances of probes that have them.
type ProbeRequest struct {
	Name     string `json:"name"`
	Instance string `json:"instance,omitempty"`
}

// ProbeResponse is the capped output of a probe, its exit code and the time it ran.
type ProbeResponse struct {
	Output    []byte `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
	ExitCode  int    `json:"exit_code"`
	At        int64  `json:"at"`
}

type HelloRequest struct {
	HostAPI       string `json:"host_api"`
	PluginVersion string `json:"plugin_version"`
	PluginID      string `json:"plugin_id"`
	// Session is the token the request arrived under; the control server sets it, it never travels on the wire.
	Session string `json:"-"`
}

type HelloResponse struct {
	HostAPI         string                `json:"host_api"`
	PluginID        string                `json:"plugin_id"`
	Granted         []manifest.Permission `json:"granted"`
	NodeID          string                `json:"node_id"`
	TrinetraVersion string                `json:"trinetra_version"`
	Dev             bool                  `json:"dev,omitempty"`
	Scope           manifest.Scope        `json:"scope,omitzero"`
}

type ConfigResponse struct {
	Revision int64                      `json:"revision"`
	Values   map[string]json.RawMessage `json:"values"`
}

type StatusReport struct {
	State   string `json:"state"` // ok | degraded | error
	Message string `json:"message,omitempty"`
}

type LogEntry struct {
	Time    int64  `json:"time,omitempty"`
	Level   string `json:"level"` // debug | info | warn | error
	Message string `json:"message"`
}

type PublishRequest struct {
	TS      int64              `json:"ts"`
	Metrics map[string]float64 `json:"metrics"`
}

type PublishResponse struct {
	Accepted int      `json:"accepted"`
	Rejected []string `json:"rejected,omitempty"`
	Dropped  bool     `json:"dropped,omitempty"`
}

type AlertRequest struct {
	Key      string `json:"key"`
	Severity string `json:"severity"` // info | warning | critical
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
}

type ResolveRequest struct {
	Key  string `json:"key"`
	Body string `json:"body,omitempty"`
}

type SeriesRequest struct {
	Metric string `json:"metric"`
	From   int64  `json:"from"`
	To     int64  `json:"to"`
	Res    int    `json:"res"`
	// Node reads another fleet node's replica; empty or SelfNodeID is this node.
	Node string `json:"node,omitempty"`
}

// AlertHistoryRequest selects past alerts by time; Limit is capped at MaxAlertHistory and defaults to DefaultAlertHistory.
type AlertHistoryRequest struct {
	From  int64 `json:"from"`
	To    int64 `json:"to,omitempty"`
	Limit int   `json:"limit,omitempty"`
}

// NotifyRequest is a one-off report a plugin sends through the notification channels.
type NotifyRequest struct {
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Severity string `json:"severity"` // info | warning | critical
}

type ContainerLogsRequest struct {
	Name  string `json:"name"`
	Lines int    `json:"lines"`
}

// CapSeriesRequest reads the series of the provider bound to Capability that match Pattern, on this node.
type CapSeriesRequest struct {
	Capability string `json:"capability"`
	Pattern    string `json:"pattern"`
	From       int64  `json:"from"`
	To         int64  `json:"to"`
	Res        int    `json:"res"`
}

// CapSeriesResponse holds the matching series keyed by contract name; Truncated is set when more matched than fit.
type CapSeriesResponse struct {
	Series    map[string][]SeriesPoint `json:"series"`
	Truncated bool                     `json:"truncated,omitempty"`
}

// CapCallRequest asks the provider bound to Capability to run Method with the JSON Request.
type CapCallRequest struct {
	Capability string          `json:"capability"`
	Method     string          `json:"method"`
	Request    json.RawMessage `json:"request"`
}

// CapCallResponse is the provider's reply, already checked against the contract.
type CapCallResponse struct {
	Response json.RawMessage `json:"response"`
}

// ServeRequest is what the host sends a provider's Plugin.Serve; CallerID is always set by the host.
type ServeRequest struct {
	Capability string          `json:"capability"`
	Method     string          `json:"method"`
	CallerID   string          `json:"caller_id"`
	Request    json.RawMessage `json:"request"`
}

// ServeResponse is a provider's reply to Plugin.Serve.
type ServeResponse struct {
	Response json.RawMessage `json:"response"`
}

// PingRequest asks the daemon to ping Host; Network is "", "ip4" or "ip6", Count defaults to 1 and TimeoutMS (per echo) to 1000.
type PingRequest struct {
	Host      string `json:"host"`
	Network   string `json:"network,omitempty"`
	Count     int    `json:"count,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// PingResponse is the address that was pinged, how many echoes were sent and answered, and one round-trip time in microseconds per echo (-1 for a lost one).
type PingResponse struct {
	Addr      string  `json:"addr"`
	Sent      int     `json:"sent"`
	Received  int     `json:"received"`
	RTTMicros []int64 `json:"rtt_micros"`
}

// LogFileInfo is one host log file a plugin may read; ID is an opaque file identity that changes when the file is rotated by rename.
type LogFileInfo struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
	ID      string `json:"id"`
}

// LogFilesResponse lists the files matching the granted patterns, sorted by path; Truncated is set when more matched than fit.
type LogFilesResponse struct {
	Files     []LogFileInfo `json:"files"`
	Truncated bool          `json:"truncated,omitempty"`
}

// ReadLogFileRequest reads up to Max bytes (default DefaultLogRead, capped at MaxLogRead) of Path from Offset; a negative Offset counts from the end.
type ReadLogFileRequest struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	Max    int    `json:"max,omitempty"`
}

// ReadLogFileResponse is the data read, the absolute offset it starts at, the file's current size and id, and whether the data reaches the end.
type ReadLogFileResponse struct {
	Data   []byte `json:"data"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	ID     string `json:"id"`
	EOF    bool   `json:"eof"`
}

// JobStatusRequest names the job to report.
type JobStatusRequest struct {
	ID string `json:"id"`
}

// ContainerActionRequest asks the host to run Verb on the container Name; Ticket is the admin's click, empty for unattended use.
type ContainerActionRequest struct {
	Name     string `json:"name"`
	Verb     string `json:"verb"`
	TimeoutS int    `json:"timeout_s,omitempty"`
	Ticket   string `json:"ticket,omitempty"`
}

// ContainerActionResponse carries the job id of a stop or restart; the other verbs finish before the call returns.
type ContainerActionResponse struct {
	Job string `json:"job,omitempty"`
}

// DockerPruneRequest asks the host to prune What: dangling, build-cache or unused; Ticket is the admin's click, empty for unattended use.
type DockerPruneRequest struct {
	What   string `json:"what"`
	Ticket string `json:"ticket,omitempty"`
}

// DockerPruneResponse carries the id of the prune job.
type DockerPruneResponse struct {
	Job string `json:"job"`
}

// ComposeUpdateRequest asks the host to pull and recreate the Compose project named Project; Ticket is the admin's click, empty for unattended use.
type ComposeUpdateRequest struct {
	Project string `json:"project"`
	Ticket  string `json:"ticket,omitempty"`
}

// ComposeUpdateResponse carries the id of the update job.
type ComposeUpdateResponse struct {
	Job string `json:"job"`
}

// PruneResult is the Result of a finished prune job.
type PruneResult struct {
	ReclaimedBytes int64 `json:"reclaimed_bytes"`
}

// Container action limits and the event sent to docker.read holders when one succeeds.
const (
	EventContainerAction = "container.action"
	MaxStopTimeoutS      = 300
	DefaultStopTimeoutS  = 10
)

// Job states.
const (
	JobRunning = "running"
	JobOK      = "ok"
	JobFailed  = "failed"
	JobTimeout = "timeout"
)

// JobStatus is the state of a job a plugin started; Output is the last JobOutputTail bytes.
type JobStatus struct {
	ID       string          `json:"id"`
	State    string          `json:"state"`
	ExitCode int             `json:"exit_code"`
	Output   string          `json:"output"`
	Result   json.RawMessage `json:"result,omitempty"`
	Started  int64           `json:"started"`
	Ended    int64           `json:"ended,omitempty"`
}

// Job limits and the event sent to the owner when a job ends.
const (
	EventJobDone     = "job.done"
	MaxJobsPerPlugin = 4
	JobOutputTail    = 16 << 10
	JobKeep          = time.Hour
	MaxKeptJobs      = 32
)

type ValidateConfigRequest struct {
	Values map[string]json.RawMessage `json:"values"`
}

type ValidateConfigResult struct {
	Errors map[string]string `json:"errors,omitempty"`
}

type EventNotice struct {
	Kind    string          `json:"kind"`
	Time    int64           `json:"time"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

const (
	EventConfigChanged  = "config.changed"
	EventAlertFired     = "alert.fire"
	EventAlertRecovered = "alert.recover"
	EventShutdown       = "shutdown"
)

// DeliverRequest asks a plugin to deliver one alert through one of its channel kinds.
type DeliverRequest struct {
	Kind     string            `json:"kind"`
	Settings map[string]string `json:"settings,omitempty"`
	Alert    DeliverAlert      `json:"alert"`
}

// DeliverAlert is the alert a channel plugin delivers; Kind is fire, recover or test.
type DeliverAlert struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Source   string `json:"source,omitempty"`
	Node     string `json:"node,omitempty"`
	Time     int64  `json:"time"`
}

// DeliverResponse is the empty success reply to a deliver call; failures are call errors.
type DeliverResponse struct{}

type UIActionRequest struct {
	PluginID  string        `json:"plugin_id"`
	Node      string        `json:"node,omitempty"`
	Request   ActionRequest `json:"request"`
	Reauth    int64         `json:"reauth,omitempty"`
	TypedHost string        `json:"typed_host,omitempty"`
	// Permission, Verb and Target record what the web showed the admin; a ticketed action is refused when the node's own reading differs.
	Permission manifest.Permission `json:"permission,omitempty"`
	Verb       string              `json:"verb,omitempty"`
	Target     string              `json:"target,omitempty"`
	Via        string              `json:"-"`
}

// ReauthWindow is how long a passkey assertion stays fresh for a critical action.
const ReauthWindow = 120 * time.Second
