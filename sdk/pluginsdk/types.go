package pluginsdk

import (
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Wire types re-exported so plugins built outside this module never import internal packages.
type (
	SlotRequest         = protocol.SlotRequest
	SlotContext         = protocol.SlotContext
	UserContext         = protocol.UserContext
	RenderResult        = protocol.RenderResult
	ActionRequest       = protocol.ActionRequest
	ActionResult        = protocol.ActionResult
	FieldErrors         = manifest.FieldErrors
	EventNotice         = protocol.EventNotice
	DeliverAlert        = protocol.DeliverAlert
	PingRequest         = protocol.PingRequest
	PingResponse        = protocol.PingResponse
	LogFileInfo         = protocol.LogFileInfo
	LogFilesResponse    = protocol.LogFilesResponse
	ReadLogFileRequest  = protocol.ReadLogFileRequest
	ReadLogFileResponse = protocol.ReadLogFileResponse
	HelloResponse       = protocol.HelloResponse
	PublishResponse     = protocol.PublishResponse
	Permission          = manifest.Permission
	Role                = manifest.Role
	Widget              = protocol.Widget
	WidgetKind          = protocol.WidgetKind
	SeriesRef           = protocol.SeriesRef
	KVItem              = protocol.KV
	StatusItem          = protocol.StatusItem
	FormField           = protocol.FormField
	TimeseriesWidget    = protocol.TimeseriesWidget
	StatWidget          = protocol.StatWidget
	TableWidget         = protocol.TableWidget
	KVWidget            = protocol.KVWidget
	LogWidget           = protocol.LogWidget
	FormWidget          = protocol.FormWidget
	ActionWidget        = protocol.ActionWidget
	TextWidget          = protocol.TextWidget
	StatusWidget        = protocol.StatusWidget
	LinkWidget          = protocol.LinkWidget
	Column              = protocol.Column
	Cell                = protocol.Cell
	RowRef              = protocol.RowRef
	RowsRequest         = protocol.RowsRequest
	RowsResult          = protocol.RowsResult
	DashboardView       = protocol.DashboardView
	ProcessCounts       = protocol.ProcessCounts
	ContainerView       = protocol.ContainerView
	DiskView            = protocol.DiskView
	NetIfaceView        = protocol.NetIfaceView
	NodeSummary         = protocol.NodeSummary
	SeriesPoint         = protocol.SeriesPoint
	AlertRecord         = protocol.AlertRecord
	PermScope           = manifest.PermScope
	JobStatus           = protocol.JobStatus
	ProbeResponse       = protocol.ProbeResponse
)

// Errors the host's calls return; match them with errors.Is.
var (
	ErrUnavailable      = protocol.ErrUnavailable
	ErrPermissionDenied = protocol.ErrPermissionDenied
	ErrProvider         = protocol.ErrProvider
	ErrRateLimited      = protocol.ErrRateLimited
	ErrTooLarge         = protocol.ErrTooLarge
	ErrDeadline         = protocol.ErrDeadline
	ErrBusy             = protocol.ErrBusy
	ErrNoLogFile        = protocol.ErrNoLogFile
	ErrTicket           = protocol.ErrTicket
	ErrUnknownJob       = protocol.ErrUnknownJob
	ErrProbeInstance    = protocol.ErrProbeInstance
	ErrNeedsRoot        = protocol.ErrNeedsRoot
	ErrNotAvailable     = protocol.ErrNotAvailable
)

const (
	PermMetricsRead    = manifest.PermMetricsRead
	PermMetricsPublish = manifest.PermMetricsPublish
	PermAlertsRead     = manifest.PermAlertsRead
	PermAlertsRaise    = manifest.PermAlertsRaise
	PermDockerRead     = manifest.PermDockerRead
	PermLogsRead       = manifest.PermLogsRead
	PermFleetRead      = manifest.PermFleetRead
	PermNetOutbound    = manifest.PermNetOutbound
	PermNetListen      = manifest.PermNetListen
	PermHWGPU          = manifest.PermHWGPU
	PermAlertsDeliver  = manifest.PermAlertsDeliver
	PermNotifySend     = manifest.PermNotifySend
	PermLogsFiles      = manifest.PermLogsFiles
	PermNetICMP        = manifest.PermNetICMP
	PermResourcesRaise = manifest.PermResourcesRaise

	RoleViewer    = manifest.RoleViewer
	RoleResponder = manifest.RoleResponder
	RoleAdmin     = manifest.RoleAdmin

	WidgetTimeseries = protocol.WidgetTimeseries
	WidgetStat       = protocol.WidgetStat
	WidgetTable      = protocol.WidgetTable
	WidgetKV         = protocol.WidgetKV
	WidgetLog        = protocol.WidgetLog
	WidgetForm       = protocol.WidgetForm
	WidgetAction     = protocol.WidgetAction
	WidgetText       = protocol.WidgetText
	WidgetStatus     = protocol.WidgetStatus
	WidgetLink       = protocol.WidgetLink

	MaxWidgetsPerSlot = protocol.MaxWidgetsPerSlot
	MaxTableRows      = protocol.MaxTableRows
	MaxTableColumns   = protocol.MaxTableColumns
	MaxLogLines       = protocol.MaxLogLines
	MaxWidgetString   = protocol.MaxWidgetString
	MaxSeriesPerChart = protocol.MaxSeriesPerChart
	MaxRowActions     = protocol.MaxRowActions
	MaxActionRows     = protocol.MaxActionRows
)
