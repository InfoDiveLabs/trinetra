package pluginhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/hostlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxContainerLogLines = 2000

// HostDeps are the host's collaborators.
type HostDeps struct {
	Inventory   func() plugin.Inventory
	Registrar   *Registrar
	Series      *SeriesGate
	Alerts      *AlertBook
	Logs        *LogSink
	Reports     *Reports
	Actions     *Actions
	Jobs        *Jobs
	Core        core.API
	Caps        capability.Resolver
	Fleet       func() core.FleetAPI
	NodeAPI     func(id string) (core.API, error)
	NodeID      string
	CoreVersion string
	Isolation   func() string
	Now         func() time.Time

	Serve   func(ctx context.Context, provider string, req protocol.ServeRequest) (json.RawMessage, error)
	Catalog func() capability.Catalog

	PingEcho    func(ctx context.Context, ip net.IP, count int, timeout, interval time.Duration) ([]time.Duration, error)
	PingResolve func(ctx context.Context, network, host string) ([]net.IP, error)
	PingAfter   func(d time.Duration) <-chan time.Time

	LogRoots func() []string
	LogOpen  func(p hostlog.Policy, path string) (*os.File, os.FileInfo, error)
	LogList  func(p hostlog.Policy, max int) ([]protocol.LogFileInfo, bool, error)

	ProbeRun     func(ctx context.Context, argv []string, max int) (out []byte, exit int, err error)
	ProbeRead    func(ctx context.Context, path string, max int) ([]byte, error)
	DockerPrefix func() []string

	ContainerDetails func(ctx context.Context) ([]ContainerDetail, error)
	Log              errlog.Logger

	ContainerResolve func(ctx context.Context, name string) (f ContainerFacts, canonical string, labelled bool, err error)
	ContainerExec    func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error)
	ContainerVerify  func(ctx context.Context, id, name string) error
	Errors           ErrorJournal

	DockerPrune func(ctx context.Context, what string, out io.Writer) error

	ComposeProject func(ctx context.Context, name string) (ComposeProject, error)
	ComposeCheck   func(p ComposeProject) error
	ComposeRun     func(ctx context.Context, p ComposeProject, step string, out io.Writer) error
}

// ContainerDetail is what one fixed docker inspect reports about a container.
type ContainerDetail struct {
	ID, Name, Image, ImageID, Health string
	Restarts                         int
	StartedAt                        int64
	Labels                           map[string]string
	Facts                            ContainerFacts
}

type watcher struct{ ch chan protocol.ConfigResponse }

// Host serves Plugin.* for authenticated plugins.
type Host struct {
	d         HostDeps
	mu        sync.Mutex
	watchers  map[string]map[*watcher]struct{}
	connected map[string]bool
	refusals  map[string]error
	ping      pingLimiter
	capCalls  capLimiter
	logRead   logLimiter
	probes    probeState
	details   detailCache
	errs      *errorSink
	jreads    journalReads
}

var _ plugin.Host = (*Host)(nil)

// NewHost returns a Host over d.
func NewHost(d HostDeps) *Host {
	if d.Now == nil {
		d.Now = time.Now
	}
	h := &Host{d: d, watchers: map[string]map[*watcher]struct{}{}, connected: map[string]bool{}, refusals: map[string]error{}, probes: newProbeState()}
	h.errs = newErrorSink(d.Errors, h.pluginVersion, d.Now)
	if d.Logs != nil {
		d.Logs.setErrors(h.errs)
	}
	return h
}

func (h *Host) inventory() plugin.Inventory {
	if h.d.Inventory == nil {
		return nil
	}
	return h.d.Inventory()
}

func (h *Host) schema(id string) *manifest.ConfigSchema {
	if inv := h.inventory(); inv != nil {
		if p, ok := inv.Get(id); ok {
			return p.Manifest.ConfigSchema
		}
	}
	return nil
}

func (h *Host) registration(id string) ([]manifest.Permission, bool, error) {
	granted, dev, ok := h.d.Registrar.Granted(id)
	if !ok {
		return nil, false, fmt.Errorf("%w: %s is not registered", protocol.ErrPermissionDenied, id)
	}
	if !h.d.Registrar.Helloed(id) {
		return nil, false, fmt.Errorf("%w: %s has not completed hello", protocol.ErrPermissionDenied, id)
	}
	return granted, dev, nil
}

func (h *Host) helloed(id string) error {
	_, _, err := h.registration(id)
	return err
}

func (h *Host) need(id, method string, perms ...manifest.Permission) error {
	granted, dev, err := h.registration(id)
	if err != nil {
		return err
	}
	if missing := manifest.Missing(granted, perms); len(missing) > 0 {
		return fmt.Errorf("%w: %s lacks %s", protocol.ErrPermissionDenied, id, missing[0])
	}
	if !dev {
		if inv := h.inventory(); inv != nil {
			if p, found := inv.Get(id); found {
				return protocol.MethodAllowedFor(method, p.Manifest.HostAPI)
			}
		}
	}
	return nil
}

// Hello admits id when its host_api range is served, its identity matches the installed manifest and it is enabled (or a dev session), and marks the registration helloed. A refused Hello clears an earlier one.
func (h *Host) Hello(id string, req protocol.HelloRequest) (protocol.HelloResponse, error) {
	granted, dev, ok := h.d.Registrar.Granted(id)
	if !ok {
		return protocol.HelloResponse{}, fmt.Errorf("%w: %s is not registered", protocol.ErrPermissionDenied, id)
	}
	if err := h.admit(id, req, dev); err != nil {
		if h.d.Registrar.ClearHello(id, req.Session) {
			h.Disconnect(id)
			h.mu.Lock()
			h.refusals[id] = err
			h.mu.Unlock()
		}
		return protocol.HelloResponse{}, err
	}
	if !h.d.Registrar.MarkHello(id, req.Session) {
		return protocol.HelloResponse{}, fmt.Errorf("%w: %s's session was replaced", protocol.ErrPermissionDenied, id)
	}
	h.mu.Lock()
	h.connected[id] = true
	delete(h.refusals, id)
	h.mu.Unlock()
	var scope manifest.Scope
	if inv := h.inventory(); inv != nil {
		if p, ok := inv.Get(id); ok {
			scope = p.GrantedScope
		}
	}
	return protocol.HelloResponse{
		HostAPI: protocol.HostAPIString(), PluginID: id, Granted: granted, NodeID: h.d.NodeID,
		TrinetraVersion: h.d.CoreVersion, Dev: dev, Scope: scope,
	}, nil
}

func (h *Host) admit(id string, req protocol.HelloRequest, dev bool) error {
	if err := protocol.HostAPICompatible("^" + strings.TrimPrefix(req.HostAPI, "^")); err != nil {
		return err
	}
	if dev {
		return nil
	}
	inv := h.inventory()
	if inv == nil {
		return protocol.ErrUnavailable
	}
	p, found := inv.Get(id)
	if !found || p.State != plugin.StateEnabled {
		return fmt.Errorf("%w: %s is not enabled", protocol.ErrPermissionDenied, id)
	}
	return checkIdentity(id, req, p.Manifest)
}

// ResetHello forgets id's completed hello and closes its config streams.
func (h *Host) ResetHello(id string) {
	h.d.Registrar.ResetHello(id)
	h.Disconnect(id)
	h.clearRefusal(id)
}

func (h *Host) clearRefusal(id string) {
	h.mu.Lock()
	delete(h.refusals, id)
	h.mu.Unlock()
}

// Forget drops every rate-limit and refusal record held for id.
func (h *Host) Forget(id string) {
	h.ForgetCalls(id)
	h.clearRefusal(id)
	h.ping.mu.Lock()
	delete(h.ping.bursts, id)
	h.ping.mu.Unlock()
	h.logRead.mu.Lock()
	delete(h.logRead.calls, id)
	delete(h.logRead.bytes, id)
	h.logRead.mu.Unlock()
	if h.d.Reports != nil {
		h.d.Reports.forget(id)
	}
	if h.d.Actions != nil {
		h.d.Actions.Forget(id)
	}
	if h.d.Jobs != nil {
		h.d.Jobs.Forget(id)
	}
	h.probes.lim.mu.Lock()
	delete(h.probes.lim.calls, id)
	h.probes.lim.mu.Unlock()
}

// JobStatus reports a job id started.
func (h *Host) JobStatus(id string, r protocol.JobStatusRequest) (protocol.JobStatus, error) {
	if err := h.need(id, protocol.MethodJobStatus); err != nil {
		return protocol.JobStatus{}, err
	}
	if h.d.Jobs == nil {
		return protocol.JobStatus{}, ErrUnknownJob
	}
	return h.d.Jobs.Status(id, r.ID)
}

// HelloRefusal returns the last refusal of id's hello, or nil after a successful one.
func (h *Host) HelloRefusal(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refusals[id]
}

func checkIdentity(id string, req protocol.HelloRequest, m manifest.Manifest) error {
	if req.PluginID == "" {
		return fmt.Errorf("plugin %s sent no manifest identity: rebuild with pluginsdk from this release or newer: %w: %w", id, protocol.ErrOldSDK, protocol.ErrIncompatible)
	}
	if req.PluginID != id {
		return fmt.Errorf("plugin_id %q does not match installed %q: %w", req.PluginID, id, protocol.ErrIncompatible)
	}
	if req.PluginVersion != m.Version {
		return fmt.Errorf("plugin_version %q does not match installed %q: %w", req.PluginVersion, m.Version, protocol.ErrIncompatible)
	}
	if req.HostAPI != m.HostAPI {
		return fmt.Errorf("host_api %q does not match installed %q: %w", req.HostAPI, m.HostAPI, protocol.ErrIncompatible)
	}
	return nil
}

// Connected reports whether id has said hello and its config stream has not since closed.
func (h *Host) Connected(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected[id]
}

// Disconnect marks id disconnected and closes its config streams.
func (h *Host) Disconnect(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.connected, id)
	for w := range h.watchers[id] {
		close(w.ch)
	}
	delete(h.watchers, id)
}

// GetConfig returns id's stored config with schema defaults applied.
func (h *Host) GetConfig(id string) (protocol.ConfigResponse, error) {
	if err := h.need(id, protocol.MethodGetConfig); err != nil {
		return protocol.ConfigResponse{}, err
	}
	inv := h.inventory()
	if inv == nil {
		return protocol.ConfigResponse{}, protocol.ErrUnavailable
	}
	cfg, err := inv.ConfigValues(id)
	if err != nil {
		return protocol.ConfigResponse{}, err
	}
	cfg.Values = manifest.WithDefaults(h.schema(id), cfg.Values)
	return cfg, nil
}

// WatchConfig streams config updates to id; the stream is latest-wins.
func (h *Host) WatchConfig(ctx context.Context, id string) (<-chan protocol.ConfigResponse, error) {
	if err := h.need(id, protocol.MethodWatchConfig); err != nil {
		return nil, err
	}
	w := &watcher{ch: make(chan protocol.ConfigResponse, 1)}
	h.mu.Lock()
	if h.watchers[id] == nil {
		h.watchers[id] = map[*watcher]struct{}{}
	}
	h.watchers[id][w] = struct{}{}
	h.mu.Unlock()
	safego.Once("plugins:watchconfig", func(context.Context) {
		<-ctx.Done()
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.watchers[id][w]; !ok {
			return
		}
		delete(h.watchers[id], w)
		close(w.ch)
		if len(h.watchers[id]) == 0 {
			delete(h.watchers, id)
			delete(h.connected, id)
		}
	})
	return w.ch, nil
}

// Notify pushes cfg to every WatchConfig stream of id (latest-wins, buffer 1).
func (h *Host) Notify(id string, cfg protocol.ConfigResponse) {
	cfg.Values = manifest.WithDefaults(h.schema(id), cfg.Values)
	h.mu.Lock()
	defer h.mu.Unlock()
	for w := range h.watchers[id] {
		select {
		case w.ch <- cfg:
		default:
			select {
			case <-w.ch:
			default:
			}
			select {
			case w.ch <- cfg:
			default:
			}
		}
	}
}

// ReportStatus records id's self-reported health.
func (h *Host) ReportStatus(id string, r protocol.StatusReport) error {
	if err := h.need(id, protocol.MethodReportStatus); err != nil {
		return err
	}
	return h.d.Logs.SetStatus(id, r, h.d.Now().Unix())
}

// Log records one log line from id.
func (h *Host) Log(id string, e protocol.LogEntry) error {
	if err := h.need(id, protocol.MethodLog); err != nil {
		return err
	}
	return h.d.Logs.Log(id, e)
}

// PublishSeries validates and submits id's metrics.
func (h *Host) PublishSeries(id string, r protocol.PublishRequest) (protocol.PublishResponse, error) {
	if err := h.need(id, protocol.MethodPublishSeries, manifest.PermMetricsPublish); err != nil {
		return protocol.PublishResponse{}, err
	}
	return h.d.Series.Publish(id, r), nil
}

// RaiseAlert raises one of id's alerts.
func (h *Host) RaiseAlert(id string, r protocol.AlertRequest) error {
	if err := h.need(id, protocol.MethodRaiseAlert, manifest.PermAlertsRaise); err != nil {
		return err
	}
	return h.d.Alerts.Raise(id, r)
}

// ResolveAlert resolves one of id's alerts.
func (h *Host) ResolveAlert(id string, r protocol.ResolveRequest) error {
	if err := h.need(id, protocol.MethodResolveAlert, manifest.PermAlertsRaise); err != nil {
		return err
	}
	return h.d.Alerts.Resolve(id, r)
}

// Snapshot returns the dashboard view, without container data unless id also holds docker.read.
func (h *Host) Snapshot(id string) (protocol.DashboardView, error) {
	if err := h.need(id, protocol.MethodSnapshot, manifest.PermMetricsRead); err != nil {
		return protocol.DashboardView{}, err
	}
	v, err := h.d.Core.Snapshot()
	if err != nil {
		return protocol.DashboardView{}, err
	}
	if h.need(id, protocol.MethodSnapshot, manifest.PermDockerRead) != nil {
		v.TopCPUContainers, v.TopMemContainers = nil, nil
		v.ContainersRunning, v.ContainersTotal = 0, 0
	}
	return v, nil
}

// Series reads a metric history, of this node or (with fleet.read) a fleet node; other plugins' namespaces are refused.
func (h *Host) Series(id string, r protocol.SeriesRequest) ([]protocol.SeriesPoint, error) {
	if err := h.need(id, protocol.MethodSeries, manifest.PermMetricsRead); err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Metric, "plugin.") && !strings.HasPrefix(r.Metric, "plugin."+id+".") {
		return nil, fmt.Errorf("%w: %s may not read another plugin's series", protocol.ErrPermissionDenied, id)
	}
	res := core.Resolution(r.Res)
	if res < core.ResRaw || res > core.ResAuto {
		res = core.ResAuto
	}
	api := h.d.Core
	if r.Node != "" && r.Node != protocol.SelfNodeID {
		if err := h.need(id, protocol.MethodSeries, manifest.PermFleetRead); err != nil {
			return nil, err
		}
		if h.d.Fleet == nil || h.d.NodeAPI == nil || h.d.Fleet() == nil {
			return nil, core.ErrNotMaster
		}
		n, err := h.d.NodeAPI(r.Node)
		if err != nil {
			return nil, err
		}
		api = n
	}
	return api.Series(r.Metric, r.From, r.To, res)
}

// ActiveAlerts lists the active alerts.
func (h *Host) ActiveAlerts(id string) ([]protocol.AlertRecord, error) {
	if err := h.need(id, protocol.MethodActiveAlerts, manifest.PermAlertsRead); err != nil {
		return nil, err
	}
	return h.d.Core.ActiveAlerts()
}

// AlertHistory lists past alerts, newest first, from r.From to r.To (zero means open-ended).
func (h *Host) AlertHistory(id string, r protocol.AlertHistoryRequest) ([]protocol.AlertRecord, error) {
	if err := h.need(id, protocol.MethodAlertHistory, manifest.PermAlertsRead); err != nil {
		return nil, err
	}
	limit := r.Limit
	if limit <= 0 {
		limit = protocol.DefaultAlertHistory
	}
	if limit > protocol.MaxAlertHistory {
		limit = protocol.MaxAlertHistory
	}
	if r.To <= 0 {
		return h.d.Core.AlertHistory(r.From, limit)
	}
	if !h.logRead.call(id, time.Now()) {
		return nil, fmt.Errorf("%w: bounded alert history reads share the %d calls a minute of log reads", protocol.ErrRateLimited, protocol.LogCallsPerMinute)
	}
	all, err := h.d.Core.AlertHistory(r.From, 0)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.AlertRecord, 0, min(len(all), limit))
	for _, a := range all {
		if a.Time <= r.To {
			out = append(out, a)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

// Containers lists containers with their live stats.
func (h *Host) Containers(id string) ([]protocol.ContainerView, error) {
	if err := h.need(id, protocol.MethodContainers, manifest.PermDockerRead); err != nil {
		return nil, err
	}
	m, err := h.d.Core.Monitoring()
	if err != nil {
		return nil, err
	}
	byName := map[string]ContainerDetail{}
	for _, d := range h.containerDetails() {
		byName[d.Name] = d
	}
	out := make([]protocol.ContainerView, 0, len(m.Containers))
	for _, c := range m.Containers {
		v := protocol.ContainerView{Name: c.Name, State: c.State, CPUPct: c.CPUPct, MemMiB: c.MemMiB}
		if d, ok := byName[c.Name]; ok {
			v.ID, v.Image, v.ImageID, v.Health, v.Restarts, v.StartedAt = d.ID, d.Image, d.ImageID, d.Health, d.Restarts, d.StartedAt
			v.Labels = allowedLabels(d.Labels)
			v.ComposeProject = v.Labels["com.docker.compose.project"]
		}
		out = append(out, v)
	}
	return out, nil
}

// wouldRefuse reports, from the cached details, whether Begin would refuse perm on target as protected; it only hides buttons, and is false only when the cache rules the target out.
func (h *Host) wouldRefuse(perm manifest.Permission, target string) bool {
	if h.d.Actions == nil {
		return false
	}
	a := h.d.Actions
	switch manifest.InfoOf(perm).Targets {
	case "containers":
		for _, d := range h.containerDetails() {
			if d.Name == target {
				_, ok := a.protect(KindContainer, target, d.Facts)
				return !ok
			}
		}
		return true
	case "projects":
		if _, ok := a.protect(KindProject, target, ContainerFacts{}); !ok {
			return true
		}
		for _, d := range h.containerDetails() {
			if d.Labels[composeProjectLabel] != target {
				continue
			}
			if _, ok := a.protect(KindContainer, d.Name, d.Facts); !ok {
				return true
			}
		}
	case "units":
		_, ok := a.protect(KindUnit, target, ContainerFacts{})
		return !ok
	case "processes":
		_, ok := a.protect(KindProcess, target, ContainerFacts{})
		return !ok
	case "guests":
		_, ok := a.protect(KindGuest, target, ContainerFacts{})
		return !ok
	}
	return false
}

// labelledContainers names the containers whose details carry trinetra.control=true.
func (h *Host) labelledContainers() map[string]bool {
	out := map[string]bool{}
	for _, d := range h.containerDetails() {
		if d.Labels[controlLabel] == "true" {
			out[d.Name] = true
		}
	}
	return out
}

const noNetworkFiles = "no hostname, hosts or resolv.conf"

// refusalReason says why Begin would refuse a container action on target as protected, and whether that is the rule for a container that has never started; a container missing from the cache is an error, so Begin's own inspect decides.
func (h *Host) refusalReason(perm manifest.Permission, target string) (string, bool, error) {
	if h.d.Actions == nil || manifest.InfoOf(perm).Targets != "containers" {
		return "", false, nil
	}
	for _, d := range h.containerDetails() {
		if d.Name != target {
			continue
		}
		reason, ok := h.d.Actions.protect(KindContainer, target, d.Facts)
		if ok {
			return "", false, nil
		}
		return reason, strings.Contains(reason, noNetworkFiles), nil
	}
	return "", false, fmt.Errorf("%w: no cached details for container %s", protocol.ErrNotFound, target)
}

const (
	detailTTL      = 10 * time.Second
	maxLabels      = 32
	maxLabelKey    = 128
	maxLabelValue  = 256
	detailLogEvery = time.Minute
)

var labelPrefixes = []string{"com.docker.compose.", "trinetra.", "org.opencontainers.image."}

const controlLabel = "trinetra.control"

// composeProjectLabel is the one com.docker.compose.project.* key plugins see; the others name host paths and stay in the cache only.
const composeProjectLabel = "com.docker.compose.project"

type detailCache struct {
	mu      sync.Mutex
	exp     time.Time
	list    []ContainerDetail
	lastLog time.Time
}

// containerDetails returns the shared, unfiltered details; callers must not modify them.
func (h *Host) containerDetails() []ContainerDetail {
	if h.d.ContainerDetails == nil {
		return nil
	}
	c := &h.details
	c.mu.Lock()
	defer c.mu.Unlock()
	now := h.d.Now()
	if now.Before(c.exp) {
		return c.list
	}
	ctx, cancel := context.WithTimeout(context.Background(), detailTTL)
	defer cancel()
	list, err := h.d.ContainerDetails(ctx)
	if err != nil {
		list = nil
		if !now.Before(c.lastLog.Add(detailLogEvery)) {
			c.lastLog = now
			h.d.Log.Warnf("plugins: container details: %v", err)
		}
	}
	c.list, c.exp = list, h.d.Now().Add(detailTTL)
	return list
}

func allowedLabels(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k, v := range in {
		if len(k) <= maxLabelKey && (k == composeProjectLabel || !strings.HasPrefix(k, composeProjectLabel+".")) && !hasControl(k) && !hasControl(v) && slices.ContainsFunc(labelPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.SortFunc(keys, func(a, b string) int {
		if (a == controlLabel) != (b == controlLabel) {
			if a == controlLabel {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	out := make(map[string]string, min(len(keys), maxLabels))
	for _, k := range keys[:min(len(keys), maxLabels)] {
		v := in[k]
		if len(v) > maxLabelValue {
			cut := maxLabelValue
			for cut > 0 && !utf8.RuneStart(v[cut]) {
				cut--
			}
			v = v[:cut]
		}
		out[k] = v
	}
	return out
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f })
}

// ContainerLogs returns up to 2000 recent log lines of a container.
func (h *Host) ContainerLogs(id string, r protocol.ContainerLogsRequest) (string, error) {
	if err := h.need(id, protocol.MethodContainerLogs, manifest.PermDockerRead, manifest.PermLogsRead); err != nil {
		return "", err
	}
	n := r.Lines
	if n <= 0 {
		n = 100
	}
	if n > maxContainerLogLines {
		n = maxContainerLogLines
	}
	return h.d.Core.ContainerLogs(r.Name, n)
}

// NotifyChannels sends one of id's reports through the notification channels.
func (h *Host) NotifyChannels(id string, r protocol.NotifyRequest) error {
	if err := h.need(id, protocol.MethodNotify, manifest.PermNotifySend); err != nil {
		return err
	}
	if h.d.Reports == nil {
		return protocol.ErrUnavailable
	}
	return h.d.Reports.Send(id, r)
}

// FleetNodes lists fleet nodes on a master.
func (h *Host) FleetNodes(id string) ([]protocol.NodeSummary, error) {
	if err := h.need(id, protocol.MethodFleetNodes, manifest.PermFleetRead); err != nil {
		return nil, err
	}
	if h.d.Fleet == nil {
		return nil, core.ErrNotMaster
	}
	f := h.d.Fleet()
	if f == nil {
		return nil, core.ErrNotMaster
	}
	return f.Nodes(core.NodeFilter{})
}
