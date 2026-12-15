package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// ErrManifest is returned by Run when Options.Manifest is missing or not a valid plugin.json.
var ErrManifest = errors.New("pluginsdk: missing or invalid embedded manifest")

// Options configures a Plugin.
type Options struct {
	// Manifest is the plugin's own plugin.json, embedded with go:embed; the SDK takes its id, version and host_api from it.
	Manifest []byte
}

// Plugin is one plugin process's connection to the Trinetra host.
type Plugin struct {
	opts Options
	args func() []string
	out  io.Writer

	mu       sync.Mutex
	getenv   func(string) string
	slots    map[string]func(ctx context.Context, req protocol.SlotRequest) ([]protocol.Widget, string, error)
	rows     map[string]func(ctx context.Context, req protocol.RowsRequest) (map[string]protocol.Cell, error)
	actions  map[string]func(ctx context.Context, req protocol.ActionRequest) (protocol.ActionResult, error)
	validate func(cfg Config) manifest.FieldErrors
	event    func(protocol.EventNotice)
	deliver  map[string]func(ctx context.Context, settings map[string]string, a protocol.DeliverAlert) error
	served   map[string]func(ctx context.Context, callerID string, req json.RawMessage) (any, error)
	onConfig func(Config)
	hello    protocol.HelloResponse
	cfg      Config
	host     *hostConn
	reports  chan struct{}
	rl       reportLimit

	reportClock func() time.Time
}

// New returns a Plugin.
func New(opts Options) *Plugin {
	return &Plugin{
		opts: opts, getenv: os.Getenv, args: func() []string { return os.Args }, out: os.Stdout,
		reports: make(chan struct{}, maxReportsInFlight),
		slots:   map[string]func(context.Context, protocol.SlotRequest) ([]protocol.Widget, string, error){},
		rows:    map[string]func(context.Context, protocol.RowsRequest) (map[string]protocol.Cell, error){},
		actions: map[string]func(context.Context, protocol.ActionRequest) (protocol.ActionResult, error){},
		deliver: map[string]func(context.Context, map[string]string, protocol.DeliverAlert) error{},
		served:  map[string]func(context.Context, string, json.RawMessage) (any, error){},
	}
}

// SetEnv replaces the environment lookup Run uses; test harnesses use it to avoid process-wide env.
func (p *Plugin) SetEnv(f func(string) string) {
	p.mu.Lock()
	p.getenv = f
	p.mu.Unlock()
}

// HandleSlot registers the renderer for a declared slot id.
func (p *Plugin) HandleSlot(slotID string, f func(ctx context.Context, req protocol.SlotRequest) ([]protocol.Widget, error)) {
	p.HandleSlotState(slotID, func(ctx context.Context, req protocol.SlotRequest) ([]protocol.Widget, string, error) {
		ws, err := f(ctx, req)
		return ws, "", err
	})
}

// HandleSlotState registers the renderer for slot slotID that also reports a state such as "unconfigured".
func (p *Plugin) HandleSlotState(slotID string, f func(ctx context.Context, req protocol.SlotRequest) (ws []protocol.Widget, state string, err error)) {
	p.mu.Lock()
	p.slots[slotID] = f
	p.mu.Unlock()
}

// HandleRows registers the cell provider for column slot slotID; keys it leaves out render empty.
func (p *Plugin) HandleRows(slotID string, f func(ctx context.Context, req RowsRequest) (map[string]protocol.Cell, error)) {
	p.mu.Lock()
	p.rows[slotID] = f
	p.mu.Unlock()
}

// HandleAction registers the handler for a declared action id.
func (p *Plugin) HandleAction(actionID string, f func(ctx context.Context, req protocol.ActionRequest) (protocol.ActionResult, error)) {
	p.mu.Lock()
	p.actions[actionID] = f
	p.mu.Unlock()
}

// HandleDeliver registers the delivery handler for a declared channel kind; a non-nil error is reported to the host as a failed delivery.
func (p *Plugin) HandleDeliver(kind string, f func(ctx context.Context, settings map[string]string, a protocol.DeliverAlert) error) {
	p.mu.Lock()
	p.deliver[kind] = f
	p.mu.Unlock()
}

// HandleValidateConfig registers the validator the host consults before saving settings.
func (p *Plugin) HandleValidateConfig(f func(cfg Config) manifest.FieldErrors) {
	p.mu.Lock()
	p.validate = f
	p.mu.Unlock()
}

// HandleEvent registers the handler for host event notices.
func (p *Plugin) HandleEvent(f func(protocol.EventNotice)) {
	p.mu.Lock()
	p.event = f
	p.mu.Unlock()
}

// OnConfig registers a callback run with the initial config and after every change.
func (p *Plugin) OnConfig(f func(Config)) {
	p.mu.Lock()
	p.onConfig = f
	p.mu.Unlock()
}

// Hello returns the host's hello response (zero before Run has connected).
func (p *Plugin) Hello() protocol.HelloResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hello
}

// Scope returns the scope the host granted this plugin (zero before Run has connected).
func (p *Plugin) Scope() manifest.Scope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hello.Scope
}

// Config returns the current settings.
func (p *Plugin) Config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

func (p *Plugin) setConfig(c protocol.ConfigResponse) {
	p.mu.Lock()
	p.cfg = Config{Revision: c.Revision, Values: c.Values}
	cb := p.onConfig
	cfg := p.cfg
	p.mu.Unlock()
	if cb != nil {
		cb(cfg)
	}
}

func (p *Plugin) hostConn() (*hostConn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.host == nil {
		return nil, errors.New("pluginsdk: not connected to the host")
	}
	return p.host, nil
}

func (p *Plugin) hostCall(method string, params, result any) error {
	h, err := p.hostConn()
	if err != nil {
		return err
	}
	return h.call(method, params, result)
}

// Run reads the TRINETRA_PLUGIN_* environment, connects to the host, serves the core's calls and blocks until ctx ends.
func (p *Plugin) Run(ctx context.Context) error {
	m, err := manifest.DecodeSource(p.opts.Manifest)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrManifest, err)
	}
	if a := p.args(); len(a) == 2 && a[1] == "manifest" {
		b, err := m.IdentityJSON()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrManifest, err)
		}
		_, err = p.out.Write(append(b, '\n'))
		return err
	}
	p.mu.Lock()
	getenv := p.getenv
	p.mu.Unlock()
	hostSock, plugSock, tokenFile := getenv(protocol.EnvHostSocket), getenv(protocol.EnvPluginSocket), getenv(protocol.EnvTokenFile)
	if hostSock == "" || plugSock == "" || tokenFile == "" {
		return fmt.Errorf("pluginsdk: %s, %s and %s must be set", protocol.EnvHostSocket, protocol.EnvPluginSocket, protocol.EnvTokenFile)
	}
	tb, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("pluginsdk: read token: %w", err)
	}
	token := strings.TrimSpace(string(tb))

	_ = os.Remove(plugSock)
	ln, err := net.Listen("unix", plugSock)
	if err != nil {
		return fmt.Errorf("pluginsdk: listen: %w", err)
	}
	_ = os.Chmod(plugSock, 0o660)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan struct{})
	go func() {
		defer close(served)
		p.serve(ctx, ln, token)
	}()
	defer func() {
		cancel()
		<-served
		_ = os.Remove(plugSock)
	}()

	h := &hostConn{path: hostSock, token: token}
	defer h.closeAll()
	req := protocol.HelloRequest{HostAPI: m.HostAPI, PluginVersion: m.Version, PluginID: m.ID}
	if err := p.connect(ctx, h, req); err != nil {
		return err
	}
	var cfg protocol.ConfigResponse
	if err := h.call(protocol.MethodGetConfig, struct{}{}, &cfg); err != nil {
		return fmt.Errorf("pluginsdk: get config: %w", err)
	}
	p.setConfig(cfg)

	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		backoff := 250 * time.Millisecond
		for ctx.Err() == nil {
			_ = watchConfig(ctx, hostSock, token, p.setConfig)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}()
	<-ctx.Done()
	<-watchDone
	return nil
}

func (p *Plugin) connect(ctx context.Context, h *hostConn, req protocol.HelloRequest) error {
	deadline := time.Now().Add(30 * time.Second)
	delay := 100 * time.Millisecond
	for {
		var resp protocol.HelloResponse
		err := h.call(protocol.MethodHello, req, &resp)
		if err == nil {
			p.mu.Lock()
			p.hello, p.host = resp, h
			p.mu.Unlock()
			return nil
		}
		if strings.Contains(err.Error(), protocol.ErrIncompatible.Error()) {
			return fmt.Errorf("pluginsdk: hello refused: %w", err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pluginsdk: hello: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if delay < 2*time.Second {
			delay *= 2
		}
	}
}

// Publish sends metrics for ts (0 = now); names are plugin-local.
func (p *Plugin) Publish(ts int64, metrics map[string]float64) (protocol.PublishResponse, error) {
	var out protocol.PublishResponse
	err := p.hostCall(protocol.MethodPublishSeries, protocol.PublishRequest{TS: ts, Metrics: metrics}, &out)
	return out, err
}

// Snapshot returns the host's live metrics view; it needs metrics.read.
func (p *Plugin) Snapshot() (protocol.DashboardView, error) {
	var out protocol.DashboardView
	err := p.hostCall(protocol.MethodSnapshot, struct{}{}, &out)
	return out, err
}

// FleetNodes returns the fleet roster (the node itself alone when not a master); it needs fleet.read.
func (p *Plugin) FleetNodes() ([]protocol.NodeSummary, error) {
	var out []protocol.NodeSummary
	err := p.hostCall(protocol.MethodFleetNodes, struct{}{}, &out)
	return out, err
}

// AlertHistory returns past alerts, newest first, between from and to (Unix seconds; to 0 means now) and at most limit (default 500, cap 1000); it needs alerts.read.
func (p *Plugin) AlertHistory(from, to int64, limit int) ([]protocol.AlertRecord, error) {
	var out []protocol.AlertRecord
	err := p.hostCall(protocol.MethodAlertHistory, protocol.AlertHistoryRequest{From: from, To: to, Limit: limit}, &out)
	return out, err
}

// Series returns history points for a stored metric between from and to (Unix seconds); it needs metrics.read.
func (p *Plugin) Series(metric string, from, to int64, res int) ([]protocol.SeriesPoint, error) {
	var out []protocol.SeriesPoint
	err := p.hostCall(protocol.MethodSeries, protocol.SeriesRequest{Metric: metric, From: from, To: to, Res: res}, &out)
	return out, err
}

// CapSeries reads the series of the provider bound to capRef that match pattern (a declared pattern with <name> or *, or a literal series), keyed by contract name, and whether the host dropped matching series to fit its limits; it needs only the permissions the contract names.
func (p *Plugin) CapSeries(capRef, pattern string, from, to int64, res int) (series map[string][]protocol.SeriesPoint, truncated bool, err error) {
	var out protocol.CapSeriesResponse
	err = p.hostCall(protocol.MethodCapSeries, protocol.CapSeriesRequest{Capability: capRef, Pattern: pattern, From: from, To: to, Res: res}, &out)
	return out.Series, out.Truncated, err
}

// Call asks the provider bound to capRef to run method with req and decodes its reply into resp; each call uses its own host connection, so a slow provider never delays Publish or ReportStatus.
func (p *Plugin) Call(ctx context.Context, capRef, method string, req, resp any) error {
	h, err := p.hostConn()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var out protocol.CapCallResponse
	if err := h.oneShot(ctx, protocol.MethodCallCapability, protocol.CapCallRequest{Capability: capRef, Method: method, Request: raw}, &out); err != nil {
		return err
	}
	if resp == nil || len(out.Response) == 0 {
		return nil
	}
	return json.Unmarshal(out.Response, resp)
}

// Serve registers the handler for a contracted method this plugin provides; capRef is "name@major". The host sets callerID to the calling plugin's id; req is the validated request body.
func (p *Plugin) Serve(capRef, method string, h func(ctx context.Context, callerID string, req json.RawMessage) (any, error)) {
	p.mu.Lock()
	p.served[serveKey(capRef, method)] = h
	p.mu.Unlock()
}

func serveKey(capRef, method string) string {
	if r, err := manifest.ParseCapRef(capRef); err == nil {
		capRef = r.Key()
	}
	return capRef + "\x00" + method
}

// Ping asks the daemon, on a connection of its own, to ping r.Host and returns one round-trip time per echo in microseconds, -1 for a lost one; it needs net.icmp and host_api ^1.2.
func (p *Plugin) Ping(r protocol.PingRequest) (protocol.PingResponse, error) {
	var out protocol.PingResponse
	h, err := p.hostConn()
	if err != nil {
		return out, err
	}
	err = h.oneShot(context.Background(), protocol.MethodPing, r, &out)
	return out, err
}

// LogFiles lists the host log files matching the patterns this plugin was granted; it needs logs.files and host_api ^1.2.
func (p *Plugin) LogFiles() (protocol.LogFilesResponse, error) {
	var out protocol.LogFilesResponse
	err := p.hostCall(protocol.MethodLogFiles, struct{}{}, &out)
	return out, err
}

// ReadLogFile reads a window of a granted host log file; it needs logs.files and host_api ^1.2.
func (p *Plugin) ReadLogFile(r protocol.ReadLogFileRequest) (protocol.ReadLogFileResponse, error) {
	var out protocol.ReadLogFileResponse
	err := p.hostCall(protocol.MethodReadLogFile, r, &out)
	return out, err
}

// NodeSeries is Series for another fleet node's replicated history; it needs metrics.read and fleet.read and works on a master.
func (p *Plugin) NodeSeries(node, metric string, from, to int64, res int) ([]protocol.SeriesPoint, error) {
	var out []protocol.SeriesPoint
	err := p.hostCall(protocol.MethodSeries, protocol.SeriesRequest{Metric: metric, From: from, To: to, Res: res, Node: node}, &out)
	return out, err
}

// ActiveAlerts returns the alerts currently active on this node; it needs alerts.read.
func (p *Plugin) ActiveAlerts() ([]protocol.AlertRecord, error) {
	var out []protocol.AlertRecord
	err := p.hostCall(protocol.MethodActiveAlerts, struct{}{}, &out)
	return out, err
}

// Containers returns this node's Docker containers with their images, health and resource use; it needs docker.read.
func (p *Plugin) Containers() ([]protocol.ContainerView, error) {
	var out []protocol.ContainerView
	err := p.hostCall(protocol.MethodContainers, struct{}{}, &out)
	return out, err
}

// ContainerLogs returns the last lines of a container's log; it needs docker.read and logs.read.
func (p *Plugin) ContainerLogs(name string, lines int) (string, error) {
	var out string
	err := p.hostCall(protocol.MethodContainerLogs, protocol.ContainerLogsRequest{Name: name, Lines: lines}, &out)
	return out, err
}

// RaiseAlert raises (or updates) the alert key with severity info, warning or critical.
func (p *Plugin) RaiseAlert(key, severity, title, body string) error {
	return p.hostCall(protocol.MethodRaiseAlert, protocol.AlertRequest{Key: key, Severity: severity, Title: title, Body: body}, nil)
}

// ResolveAlert resolves the alert key.
func (p *Plugin) ResolveAlert(key, body string) error {
	return p.hostCall(protocol.MethodResolveAlert, protocol.ResolveRequest{Key: key, Body: body}, nil)
}

// Notify sends a one-off message through the operator's notification channels; severity is info, warning or critical. It needs notify.send and is limited to 6 per hour.
func (p *Plugin) Notify(title, body, severity string) error {
	return p.hostCall(protocol.MethodNotify, protocol.NotifyRequest{Title: title, Body: body, Severity: severity}, nil)
}

// ReportStatus reports health: state is ok, degraded or error.
func (p *Plugin) ReportStatus(state, message string) error {
	return p.hostCall(protocol.MethodReportStatus, protocol.StatusReport{State: state, Message: message}, nil)
}

// Logf sends a log line to the host (level debug, info, warn or error); it falls back to stderr when the host is unreachable.
func (p *Plugin) Logf(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if err := p.hostCall(protocol.MethodLog, protocol.LogEntry{Level: level, Message: msg}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] %s\n", level, msg)
	}
}

// JobStatus reports a job this plugin started through a broker call; it needs host_api ^1.3.
func (p *Plugin) JobStatus(id string) (protocol.JobStatus, error) {
	var out protocol.JobStatus
	err := p.hostCall(protocol.MethodJobStatus, protocol.JobStatusRequest{ID: id}, &out)
	return out, err
}

// Probe runs the compiled-in read-only host probe name (instance picks one of a probe's listed instances); it needs the probe's permission and host_api ^1.3.
func (p *Plugin) Probe(name, instance string) (protocol.ProbeResponse, error) {
	var out protocol.ProbeResponse
	err := p.hostCall(protocol.MethodProbe, protocol.ProbeRequest{Name: name, Instance: instance}, &out)
	return out, err
}

// ContainerAction asks the host to start, stop, restart, pause, unpause or kill a container; it needs docker.control and host_api ^1.3.
func (p *Plugin) ContainerAction(r protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error) {
	var out protocol.ContainerActionResponse
	err := p.hostCall(protocol.MethodContainerAction, r, &out)
	return out, err
}

// ComposeUpdate asks the host to pull and recreate the Compose project named project, with the compose files its own labels name, and returns the job id; it needs docker.update and host_api ^1.3.
func (p *Plugin) ComposeUpdate(project, ticket string) (protocol.ComposeUpdateResponse, error) {
	var out protocol.ComposeUpdateResponse
	err := p.hostCall(protocol.MethodComposeUpdate, protocol.ComposeUpdateRequest{Project: project, Ticket: ticket}, &out)
	return out, err
}

// DockerPrune asks the host to prune dangling images, the build cache, or images no container uses that were created more than 24 hours ago, and returns the job id; it needs docker.prune and host_api ^1.3.
func (p *Plugin) DockerPrune(what, ticket string) (protocol.DockerPruneResponse, error) {
	var out protocol.DockerPruneResponse
	err := p.hostCall(protocol.MethodDockerPrune, protocol.DockerPruneRequest{What: what, Ticket: ticket}, &out)
	return out, err
}
