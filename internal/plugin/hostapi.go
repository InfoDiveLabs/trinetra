package plugin

import (
	"context"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Host serves Plugin.* for the authenticated plugin id; the control layer has already applied the method allowlist.
type Host interface {
	Hello(id string, req protocol.HelloRequest) (protocol.HelloResponse, error)
	GetConfig(id string) (protocol.ConfigResponse, error)
	WatchConfig(ctx context.Context, id string) (<-chan protocol.ConfigResponse, error)
	ReportStatus(id string, r protocol.StatusReport) error
	Log(id string, e protocol.LogEntry) error
	PublishSeries(id string, r protocol.PublishRequest) (protocol.PublishResponse, error)
	RaiseAlert(id string, r protocol.AlertRequest) error
	ResolveAlert(id string, r protocol.ResolveRequest) error
	Snapshot(id string) (protocol.DashboardView, error)
	Series(id string, r protocol.SeriesRequest) ([]protocol.SeriesPoint, error)
	ActiveAlerts(id string) ([]protocol.AlertRecord, error)
	Containers(id string) ([]protocol.ContainerView, error)
	ContainerLogs(id string, r protocol.ContainerLogsRequest) (string, error)
	FleetNodes(id string) ([]protocol.NodeSummary, error)
	AlertHistory(id string, r protocol.AlertHistoryRequest) ([]protocol.AlertRecord, error)
	NotifyChannels(id string, r protocol.NotifyRequest) error
	CapSeries(id string, r protocol.CapSeriesRequest) (protocol.CapSeriesResponse, error)
	CallCapability(ctx context.Context, id string, r protocol.CapCallRequest) (protocol.CapCallResponse, error)
	Ping(id string, r protocol.PingRequest) (protocol.PingResponse, error)
	LogFiles(id string) (protocol.LogFilesResponse, error)
	ReadLogFile(id string, r protocol.ReadLogFileRequest) (protocol.ReadLogFileResponse, error)
	Probe(id string, r protocol.ProbeRequest) (protocol.ProbeResponse, error)
	JobStatus(id string, r protocol.JobStatusRequest) (protocol.JobStatus, error)
	ContainerAction(id string, r protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error)
	DockerPrune(id string, r protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error)
	ComposeUpdate(id string, r protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error)
	ReportError(id string, r protocol.ErrorReport) error
	Errors(id string, q protocol.ErrorsQuery) (protocol.ErrorsResponse, error)
	Error(id string, r protocol.ErrorRequest) (protocol.ErrorDetail, error)
}
