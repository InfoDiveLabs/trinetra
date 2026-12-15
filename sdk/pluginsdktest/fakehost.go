// Package pluginsdktest is a fake Trinetra host for testing plugins built on pluginsdk.
package pluginsdktest

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const fakeToken = "fakehost-token"

// FakeHost serves the Plugin.* host API in memory and can call the plugin under test.
type FakeHost struct {
	t       testing.TB
	id      string
	granted []manifest.Permission
	allowed map[string]bool
	dir     string
	hostSck string
	plugSck string
	tokFile string
	ln      net.Listener

	mu        sync.Mutex
	cfg       protocol.ConfigResponse
	published []protocol.PublishRequest
	seriesCap int
	known     map[string]bool
	alerts    []protocol.AlertRequest
	resolved  []protocol.ResolveRequest
	notified  []protocol.NotifyRequest
	status    protocol.StatusReport
	logs      []protocol.LogEntry
	hellos    int
	declared  string
	helloErr  string
	snapshot  protocol.DashboardView
	fleet     []protocol.NodeSummary
	conts     []protocol.ContainerView
	contLogs  map[string]string
	series    map[string][]protocol.SeriesPoint
	capSeries map[string]map[string][]protocol.SeriesPoint
	capUnav   map[string]string
	capTrunc  map[string]bool
	capReply  map[string]capReply
	capGate   <-chan struct{}
	pingFn    func(protocol.PingRequest) (protocol.PingResponse, error)
	logFiles  map[string]*fakeLog
	logSeq    int
	logErr    string
	logThrot  int
	logTrunc  bool
	active    []protocol.AlertRecord
	nodeSer   map[string][]protocol.SeriesPoint
	history   []protocol.AlertRecord
	watchers  map[chan protocol.ConfigResponse]struct{}
	scope     manifest.Scope
	manifest  manifest.Manifest
	jobs      map[string]protocol.JobStatus
	probes    map[string]fakeProbe
	live      map[string]fakeTicket
	ticketSeq int
	now       func() time.Time
	nodeName  string
	tickets   []string
	contActFn func(protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error)
	contActs  []protocol.ContainerActionRequest
	pruneFn   func(protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error)
	updateFn  func(protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error)
	reports   []protocol.ErrorReport
	errResp   protocol.ErrorsResponse
	errDetail map[string]protocol.ErrorDetail
	refused   map[string]bool
	cancel    context.CancelFunc
	done      chan struct{}
}

// New starts a fake host for plugin id holding the granted permissions and the initial config values.
func New(t testing.TB, id string, granted []manifest.Permission, config map[string]any) *FakeHost {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pf")
	if err != nil {
		t.Fatal(err)
	}
	h := &FakeHost{
		t: t, id: id, granted: granted, allowed: protocol.AllowedMethods(granted), dir: dir,
		hostSck: filepath.Join(dir, "h.sock"), plugSck: filepath.Join(dir, "p.sock"), tokFile: filepath.Join(dir, "token"),
		watchers: map[chan protocol.ConfigResponse]struct{}{},
	}
	h.cfg = protocol.ConfigResponse{Revision: 1, Values: encode(t, config)}
	if err := os.WriteFile(h.tokFile, []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", h.hostSck)
	if err != nil {
		t.Fatal(err)
	}
	h.ln = ln
	go h.accept()
	t.Cleanup(h.close)
	return h
}

func encode(t testing.TB, m map[string]any) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

func (h *FakeHost) close() {
	h.mu.Lock()
	cancel, done := h.cancel, h.done
	h.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	h.ln.Close()
	os.RemoveAll(h.dir)
}

// PluginSocket is the socket the plugin under test serves on.
func (h *FakeHost) PluginSocket() string { return h.plugSck }

// Token is the secret the core presents to the plugin.
func (h *FakeHost) Token() string { return fakeToken }

// RefuseHello makes the fake host answer every Hello with msg as an error.
func (h *FakeHost) RefuseHello(msg string) {
	h.mu.Lock()
	h.helloErr = msg
	h.mu.Unlock()
}

// Env is the TRINETRA_PLUGIN_* environment that points a plugin at this fake host.
func (h *FakeHost) Env() map[string]string {
	return map[string]string{
		protocol.EnvPluginID: h.id, protocol.EnvHostSocket: h.hostSck, protocol.EnvPluginSocket: h.plugSck,
		protocol.EnvTokenFile: h.tokFile, protocol.EnvDataDir: h.dir,
	}
}

// Start runs p against the fake host in a goroutine and returns once it has connected; it stops on test cleanup.
func (h *FakeHost) Start(p *pluginsdk.Plugin) {
	h.t.Helper()
	env := map[string]string{
		protocol.EnvPluginID: h.id, protocol.EnvHostSocket: h.hostSck, protocol.EnvPluginSocket: h.plugSck,
		protocol.EnvTokenFile: h.tokFile, protocol.EnvDataDir: h.dir,
	}
	p.SetEnv(func(k string) string { return env[k] })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	h.mu.Lock()
	h.cancel, h.done = cancel, done
	h.mu.Unlock()
	go func() {
		defer close(done)
		if err := p.Run(ctx); err != nil {
			h.t.Errorf("plugin Run: %v", err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		ready := h.hellos > 0 && len(h.watchers) > 0
		h.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatal("pluginsdktest: plugin did not connect to the fake host")
}

// SetSeriesCap makes the fake host reject new metric names once n distinct names were accepted, like the real per-plugin cap.
func (h *FakeHost) SetSeriesCap(n int) {
	h.mu.Lock()
	h.seriesCap = n
	h.mu.Unlock()
}

func (h *FakeHost) gate(p protocol.PublishRequest) protocol.PublishResponse {
	if len(p.Metrics) > protocol.MaxPublishPerCall {
		names := make([]string, 0, len(p.Metrics))
		for n := range p.Metrics {
			names = append(names, n)
		}
		sort.Strings(names)
		return protocol.PublishResponse{Rejected: names[:min(len(names), 20)]}
	}
	if h.known == nil {
		h.known = map[string]bool{}
	}
	var resp protocol.PublishResponse
	for name, v := range p.Metrics {
		if protocol.CheckSeriesName(h.id, name, v) != nil {
			resp.Rejected = append(resp.Rejected, name)
			continue
		}
		if h.seriesCap > 0 && !h.known[name] && len(h.known) >= h.seriesCap {
			resp.Rejected = append(resp.Rejected, name)
			continue
		}
		h.known[name] = true
		resp.Accepted++
	}
	sort.Strings(resp.Rejected)
	return resp
}

// SetConfig replaces the config values and pushes the change to the plugin.
func (h *FakeHost) SetConfig(values map[string]any) {
	h.mu.Lock()
	h.cfg = protocol.ConfigResponse{Revision: h.cfg.Revision + 1, Values: encode(h.t, values)}
	cfg := h.cfg
	for ch := range h.watchers {
		select {
		case ch <- cfg:
		default:
			select {
			case <-ch:
			default:
			}
			ch <- cfg
		}
	}
	h.mu.Unlock()
}

// SetSnapshot sets the view Plugin.Snapshot returns.
func (h *FakeHost) SetSnapshot(v protocol.DashboardView) {
	h.mu.Lock()
	h.snapshot = v
	h.mu.Unlock()
}

// SetFleetNodes sets the roster Plugin.FleetNodes returns.
func (h *FakeHost) SetFleetNodes(n []protocol.NodeSummary) {
	h.mu.Lock()
	h.fleet = n
	h.mu.Unlock()
}

// SetContainers sets the list Plugin.Containers returns.
func (h *FakeHost) SetContainers(c []protocol.ContainerView) {
	h.mu.Lock()
	h.conts = c
	h.mu.Unlock()
}

// SetContainerLogs sets the text Plugin.ContainerLogs returns for name.
func (h *FakeHost) SetContainerLogs(name, logs string) {
	h.mu.Lock()
	if h.contLogs == nil {
		h.contLogs = map[string]string{}
	}
	h.contLogs[name] = logs
	h.mu.Unlock()
}

// SetSeries sets the points Plugin.Series returns for metric.
func (h *FakeHost) SetSeries(metric string, pts []protocol.SeriesPoint) {
	h.mu.Lock()
	if h.series == nil {
		h.series = map[string][]protocol.SeriesPoint{}
	}
	h.series[metric] = pts
	h.mu.Unlock()
}

// SetPing sets the function that answers Plugin.Ping, which must not call the fake host; without one the fake host answers every echo with 1 ms.
func (h *FakeHost) SetPing(fn func(protocol.PingRequest) (protocol.PingResponse, error)) {
	h.mu.Lock()
	h.pingFn = fn
	h.mu.Unlock()
}

type fakeLog struct {
	id   string
	data []byte
}

func (h *FakeHost) newLogID() string {
	h.logSeq++
	return fmt.Sprintf("fa:%x", h.logSeq)
}

// SetLogFile sets the content of the fake host log file at path; an existing file keeps its id, so a shorter content is a truncation.
func (h *FakeHost) SetLogFile(path, content string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.logFiles == nil {
		h.logFiles = map[string]*fakeLog{}
	}
	f, ok := h.logFiles[path]
	if !ok {
		f = &fakeLog{id: h.newLogID()}
		h.logFiles[path] = f
	}
	f.data = []byte(content)
}

// RotateLogFile renames the fake log file at path to path+".1" and leaves a new empty file with a new id at path.
func (h *FakeHost) RotateLogFile(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.logFiles == nil {
		h.logFiles = map[string]*fakeLog{}
	}
	if f, ok := h.logFiles[path]; ok {
		h.logFiles[path+".1"] = f
	}
	h.logFiles[path] = &fakeLog{id: h.newLogID()}
}

// ThrottleLogFile makes the next n Plugin.LogFiles and Plugin.ReadLogFile calls fail with a rate-limit error.
func (h *FakeHost) ThrottleLogFile(n int) {
	h.mu.Lock()
	h.logThrot = n
	h.mu.Unlock()
}

// RemoveLogFile deletes the fake log file at path.
func (h *FakeHost) RemoveLogFile(path string) {
	h.mu.Lock()
	delete(h.logFiles, path)
	h.mu.Unlock()
}

// SetLogFilesTruncated makes Plugin.LogFiles report that it dropped entries.
func (h *FakeHost) SetLogFilesTruncated(v bool) {
	h.mu.Lock()
	h.logTrunc = v
	h.mu.Unlock()
}

func (h *FakeHost) throttled() error {
	if h.logThrot > 0 {
		h.logThrot--
		return fmt.Errorf("%w: log reads rate limited", protocol.ErrRateLimited)
	}
	return nil
}

// SetLogFileError makes Plugin.LogFiles and Plugin.ReadLogFile fail with msg; an empty msg restores them.
func (h *FakeHost) SetLogFileError(msg string) {
	h.mu.Lock()
	h.logErr = msg
	h.mu.Unlock()
}

// SetCapSeries sets the series Plugin.CapSeries returns for capRef, keyed by contract name.
func (h *FakeHost) SetCapSeries(capRef string, series map[string][]protocol.SeriesPoint) {
	h.mu.Lock()
	if h.capSeries == nil {
		h.capSeries = map[string]map[string][]protocol.SeriesPoint{}
	}
	h.capSeries[capRef] = series
	h.mu.Unlock()
}

// SetCapTruncated makes Plugin.CapSeries for capRef report that the host dropped series.
func (h *FakeHost) SetCapTruncated(capRef string, v bool) {
	h.mu.Lock()
	if h.capTrunc == nil {
		h.capTrunc = map[string]bool{}
	}
	h.capTrunc[capRef] = v
	h.mu.Unlock()
}

type capReply struct {
	resp any
	err  error
}

// SetCapReply sets what Plugin.CallCapability answers for method of capRef: resp, or err when non-nil.
func (h *FakeHost) SetCapReply(capRef, method string, resp any, err error) {
	h.mu.Lock()
	if h.capReply == nil {
		h.capReply = map[string]capReply{}
	}
	h.capReply[capRef+"\x00"+method] = capReply{resp, err}
	h.mu.Unlock()
}

// SetCapGate makes every Plugin.CallCapability wait until gate is closed before it answers.
func (h *FakeHost) SetCapGate(gate <-chan struct{}) {
	h.mu.Lock()
	h.capGate = gate
	h.mu.Unlock()
}

// CallServe calls the plugin's Plugin.Serve handler for method of capRef as callerID and returns its raw response.
func (h *FakeHost) CallServe(capRef, method, callerID string, req any) (json.RawMessage, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var out protocol.ServeResponse
	if err := h.Call(protocol.CallServe, protocol.ServeRequest{Capability: capRef, Method: method, CallerID: callerID, Request: raw}, &out); err != nil {
		return nil, err
	}
	return out.Response, nil
}

// SetCapUnavailable makes Plugin.CapSeries for capRef fail with ErrUnavailable and reason.
func (h *FakeHost) SetCapUnavailable(capRef, reason string) {
	h.mu.Lock()
	if h.capUnav == nil {
		h.capUnav = map[string]string{}
	}
	h.capUnav[capRef] = reason
	h.mu.Unlock()
}

func capMatch(pattern, key string) bool {
	for _, tok := range []string{"*", "<name>"} {
		if pre, suf, ok := strings.Cut(pattern, tok); ok {
			return len(key) > len(pre)+len(suf) && strings.HasPrefix(key, pre) && strings.HasSuffix(key, suf)
		}
	}
	return key == pattern
}

// SetNodeSeries sets the points Plugin.Series returns for metric on fleet node.
func (h *FakeHost) SetNodeSeries(node, metric string, pts []protocol.SeriesPoint) {
	h.mu.Lock()
	if h.nodeSer == nil {
		h.nodeSer = map[string][]protocol.SeriesPoint{}
	}
	h.nodeSer[node+"\x00"+metric] = pts
	h.mu.Unlock()
}

// SetAlertHistory sets the records Plugin.AlertHistory filters by From, To and Limit.
func (h *FakeHost) SetAlertHistory(recs []protocol.AlertRecord) {
	h.mu.Lock()
	h.history = recs
	h.mu.Unlock()
}

// SetActiveAlerts sets the list Plugin.ActiveAlerts returns.
func (h *FakeHost) SetActiveAlerts(a []protocol.AlertRecord) {
	h.mu.Lock()
	h.active = a
	h.mu.Unlock()
}

// Published returns every PublishSeries request received.
func (h *FakeHost) Published() []protocol.PublishRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.PublishRequest(nil), h.published...)
}

// Alerts returns the raised alerts in order.
func (h *FakeHost) Alerts() []protocol.AlertRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.AlertRequest(nil), h.alerts...)
}

// Resolved returns the resolve requests in order.
func (h *FakeHost) Resolved() []protocol.ResolveRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.ResolveRequest(nil), h.resolved...)
}

// Notified returns the Plugin.Notify requests received.
func (h *FakeHost) Notified() []protocol.NotifyRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.NotifyRequest(nil), h.notified...)
}

// Status returns the last reported status.
func (h *FakeHost) Status() protocol.StatusReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

// Logs returns the log lines received.
func (h *FakeHost) Logs() []protocol.LogEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]protocol.LogEntry(nil), h.logs...)
}

// Render calls the plugin's RenderSlot for slotID as an admin user; it returns an error for a link widget the web would not show and for Params the web would drop.
func (h *FakeHost) Render(slotID string, ctx protocol.SlotContext) (protocol.RenderResult, error) {
	var out protocol.RenderResult
	if err := h.checkParams(slotID, ctx.Params); err != nil {
		return out, err
	}
	err := h.Call(protocol.CallRenderSlot, protocol.SlotRequest{SlotID: slotID, Context: ctx,
		User: protocol.UserContext{Name: "tester", Role: manifest.RoleAdmin}}, &out)
	if err != nil {
		return out, err
	}
	for i, w := range out.Widgets {
		if err := checkWidgetText(w); err != nil {
			return out, fmt.Errorf("pluginsdktest: widget %d: %w", i, err)
		}
		if err := h.checkWidgetLinks(w); err != nil {
			return out, fmt.Errorf("pluginsdktest: widget %d: %w", i, err)
		}
	}
	return out, nil
}

// checkParams refuses Params the host would never send, by the same rule the host follows (protocol.CheckSlotParams) for the slot kinds the manifest declares under slotID.
func (h *FakeHost) checkParams(slotID string, params map[string]string) error {
	h.mu.Lock()
	m := h.manifest
	h.mu.Unlock()
	kinds := []manifest.Slot{manifest.SlotNavPage, manifest.SlotAlertSection}
	if m.ID != "" {
		kinds = kinds[:0]
		for _, s := range m.Contributes.Slots {
			if s.ID == slotID {
				kinds = append(kinds, s.Slot)
			}
		}
		if len(kinds) == 0 {
			if len(params) > 0 {
				return fmt.Errorf("pluginsdktest: slot %s is not declared, so the host sends it no params", slotID)
			}
			return nil
		}
	}
	var errs []error
	for _, k := range kinds {
		err := protocol.CheckSlotParams(k, params)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
	}
	return fmt.Errorf("pluginsdktest: %w", errors.Join(errs...))
}

var errBidiC1 = errors.New("the host refuses a bidi or C1 control character here")

// checkWidgetText refuses the widget texts the host refuses for a bidi or C1 control character.
func checkWidgetText(w protocol.Widget) error {
	if protocol.HasBidiOrC1(w.Title) {
		return fmt.Errorf("title: %w", errBidiC1)
	}
	switch {
	case w.Kind == protocol.WidgetKV && w.KV != nil:
		for i, kv := range w.KV.Items {
			if protocol.HasBidiOrC1(kv.Key) {
				return fmt.Errorf("item %d key: %w", i, errBidiC1)
			}
		}
	case w.Kind == protocol.WidgetStatus && w.Status != nil:
		for i, it := range w.Status.Items {
			if protocol.HasBidiOrC1(it.Name) {
				return fmt.Errorf("item %d name: %w", i, errBidiC1)
			}
		}
	case w.Kind == protocol.WidgetForm && w.Form != nil:
		if protocol.HasBidiOrC1(w.Form.Submit) {
			return fmt.Errorf("submit label: %w", errBidiC1)
		}
		for i, f := range w.Form.Fields {
			if protocol.HasBidiOrC1(f.Label) {
				return fmt.Errorf("field %d label: %w", i, errBidiC1)
			}
		}
	case w.Kind == protocol.WidgetTable && w.Table != nil:
		for i, c := range w.Table.Columns {
			if protocol.HasBidiOrC1(c) {
				return fmt.Errorf("column %d label: %w", i, errBidiC1)
			}
		}
		for i, c := range w.Table.Cols {
			if protocol.HasBidiOrC1(c.Label) {
				return fmt.Errorf("column %d label: %w", i, errBidiC1)
			}
		}
		for i, row := range w.Table.Cells {
			for j, c := range row {
				if protocol.HasBidiOrC1(c.Text) {
					return fmt.Errorf("cell %d,%d: %w", i, j, errBidiC1)
				}
			}
		}
	case w.Kind == protocol.WidgetLink && w.Link != nil:
		if protocol.HasBidiOrC1(w.Link.Text) {
			return fmt.Errorf("link text: %w", errBidiC1)
		}
		for i, l := range w.Link.Links {
			if protocol.HasBidiOrC1(l.Label) {
				return fmt.Errorf("link %d label: %w", i, errBidiC1)
			}
		}
	}
	return nil
}

func (h *FakeHost) checkWidgetLinks(w protocol.Widget) error {
	switch {
	case w.Kind == protocol.WidgetLink:
		return h.checkLinkWidget(w.Link)
	case w.Kind == protocol.WidgetStat && w.Stat != nil && w.Stat.Href != "":
		return h.checkLinkURL(w.Stat.Href)
	case w.Kind == protocol.WidgetTable && w.Table != nil:
		for _, row := range w.Table.Cells {
			for _, c := range row {
				if c.Href == "" {
					continue
				}
				if err := h.checkLinkURL(c.Href); err != nil {
					return fmt.Errorf("cell link %.40q: %w", c.Href, err)
				}
			}
		}
	}
	return nil
}

// RenderRows calls the plugin's RenderRows for column slot slotID as role, under the host's deadline and result checks.
// It is stricter than the host: one bad cell (bidi, C1, control character, or text over 120 bytes) fails the whole call, where the host blanks or clips that cell; a meter range is not checked here, the host clamps it.
func (h *FakeHost) RenderRows(slotID string, rows []protocol.RowRef, role manifest.Role) (protocol.RowsResult, error) {
	if len(rows) > protocol.MaxHookRows {
		return protocol.RowsResult{}, fmt.Errorf("pluginsdktest: %d rows, limit %d", len(rows), protocol.MaxHookRows)
	}
	for _, r := range rows {
		if !protocol.ValidRowKey(r.Key) {
			return protocol.RowsResult{}, fmt.Errorf("pluginsdktest: invalid row key %.40q", r.Key)
		}
	}
	req := protocol.RowsRequest{SlotID: slotID, Rows: rows, Role: role}
	h.mu.Lock()
	for _, d := range h.manifest.Contributes.Slots {
		if d.ID == slotID && d.Slot.RowColumn() {
			req.Slot = d.Slot
		}
	}
	h.mu.Unlock()
	var out protocol.RowsResult
	if err := h.call(protocol.CallRenderRows, req, &out, protocol.RenderRowsTimeout); err != nil {
		return protocol.RowsResult{}, err
	}
	if err := protocol.CheckRowsResult(req, out); err != nil {
		return protocol.RowsResult{}, fmt.Errorf("pluginsdktest: %w", err)
	}
	for k, c := range out.Cells {
		if protocol.HasBidiOrC1(c.Text) || strings.ContainsFunc(c.Text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return protocol.RowsResult{}, fmt.Errorf("pluginsdktest: row %.40q: cell text: %w", k, errBidiC1)
		}
		if c.Href == "" {
			continue
		}
		if err := h.checkLinkURL(c.Href); err != nil {
			return protocol.RowsResult{}, fmt.Errorf("pluginsdktest: row %.40q: %w", k, err)
		}
	}
	return out, nil
}

// Invoke calls the plugin's InvokeAction.
func (h *FakeHost) Invoke(req protocol.ActionRequest) (protocol.ActionResult, error) {
	return h.invoke(protocol.UIActionRequest{Request: req}, true)
}

// InvokeUI is Invoke with the passkey time and typed host name a critical action needs.
// Callers must set Permission, Verb and Target on a ticketed action, as the web does; otherwise it is refused.
func (h *FakeHost) InvokeUI(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	return h.invoke(r, false)
}

func (h *FakeHost) invoke(r protocol.UIActionRequest, fill bool) (protocol.ActionResult, error) {
	req := r.Request
	if req.User.Role == "" {
		req.User = protocol.UserContext{Name: "tester", Role: manifest.RoleAdmin}
	}
	req.Ticket = ""
	h.mu.Lock()
	err := h.gateAction(&req, r, fill)
	h.mu.Unlock()
	if err != nil {
		return protocol.ActionResult{}, err
	}
	var out protocol.ActionResult
	err = h.Call(protocol.CallInvokeAction, req, &out)
	return out, err
}

// Deliver calls the plugin's alert delivery handler for channel kind.
func (h *FakeHost) Deliver(kind string, settings map[string]string, a protocol.DeliverAlert) error {
	var out protocol.DeliverResponse
	return h.Call(protocol.CallDeliver, protocol.DeliverRequest{Kind: kind, Settings: settings, Alert: a}, &out)
}

type reply struct {
	Hello  string          `json:"hello"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// Call makes one raw core-to-plugin call over the plugin socket.
func (h *FakeHost) Call(method string, params, result any) error {
	return h.call(method, params, result, 5*time.Second)
}

func (h *FakeHost) call(method string, params, result any, timeout time.Duration) error {
	conn, err := net.DialTimeout("unix", h.plugSck, 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	r := bufio.NewReader(conn)
	if err := protocol.WriteFrame(conn, protocol.Hello{Hello: protocol.PluginHelloMagic, Version: protocol.PluginProtocolVersion, Token: fakeToken}); err != nil {
		return err
	}
	var hr reply
	if err := protocol.ReadFrame(r, &hr); err != nil {
		return err
	}
	if hr.Hello != protocol.PluginHelloMagic {
		return errString(hr.Error)
	}
	raw, _ := json.Marshal(params)
	if err := protocol.WriteFrame(conn, protocol.Request{ID: 1, Method: method, Params: raw}); err != nil {
		return err
	}
	var resp reply
	if err := protocol.ReadFrame(r, &resp); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("%w: %s after %v", protocol.ErrDeadline, method, timeout)
		}
		return err
	}
	if !resp.OK {
		return errString(resp.Error)
	}
	return json.Unmarshal(resp.Result, result)
}

type errString string

func (e errString) Error() string { return string(e) }

func (h *FakeHost) accept() {
	for {
		c, err := h.ln.Accept()
		if err != nil {
			return
		}
		go h.serve(c)
	}
}

func (h *FakeHost) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	var hello protocol.Hello
	if protocol.ReadFrame(r, &hello) != nil {
		return
	}
	if hello.Hello != protocol.ControlHelloMagic || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(fakeToken)) != 1 {
		_ = protocol.WriteFrame(c, protocol.Response{Error: "control: invalid token"})
		return
	}
	_ = protocol.WriteFrame(c, protocol.Hello{Hello: protocol.ControlHelloMagic, Version: protocol.ControlProtocolVersion})
	for {
		var req protocol.Request
		if protocol.ReadFrame(r, &req) != nil {
			return
		}
		h.mu.Lock()
		refused := h.refused[req.Method]
		h.mu.Unlock()
		if refused {
			if protocol.WriteFrame(c, protocol.Response{ID: req.ID, Error: fmt.Sprintf("control: unknown method %q", req.Method)}) != nil {
				return
			}
			continue
		}
		if !h.allowed[req.Method] && req.Method != protocol.MethodErrors && req.Method != protocol.MethodError {
			_ = protocol.WriteFrame(c, protocol.Response{ID: req.ID, Error: "control: method \"" + req.Method + "\" not permitted for this token"})
			continue
		}
		if req.Method == protocol.MethodWatchConfig {
			h.stream(c, r, req.ID)
			return
		}
		res, err := h.handleCall(req)
		resp := protocol.Response{ID: req.ID}
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.OK = true
			resp.Result, _ = json.Marshal(res)
		}
		if protocol.WriteFrame(c, resp) != nil {
			return
		}
	}
}

func (h *FakeHost) stream(c net.Conn, r *bufio.Reader, reqID int) {
	ch := make(chan protocol.ConfigResponse, 1)
	h.mu.Lock()
	h.watchers[ch] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.watchers, ch)
		h.mu.Unlock()
	}()
	if protocol.WriteFrame(c, protocol.Response{ID: reqID, OK: true}) != nil {
		return
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			if _, err := r.ReadByte(); err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-gone:
			return
		case cfg := <-ch:
			b, _ := json.Marshal(cfg)
			if protocol.WriteFrame(c, protocol.Response{ID: protocol.StreamID, OK: true, Result: b}) != nil {
				return
			}
		}
	}
}

func decode(req protocol.Request, v any) error {
	if len(req.Params) == 0 {
		return nil
	}
	return json.Unmarshal(req.Params, v)
}

func (h *FakeHost) handleCall(req protocol.Request) (any, error) {
	if req.Method != protocol.MethodCallCapability {
		return h.handle(req)
	}
	var r protocol.CapCallRequest
	if err := decode(req, &r); err != nil {
		return nil, err
	}
	h.mu.Lock()
	gate := h.capGate
	rep, ok := h.capReply[r.Capability+"\x00"+r.Method]
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s %s is not available: no reply set", protocol.ErrUnavailable, r.Capability, r.Method)
	}
	if rep.err != nil {
		return nil, rep.err
	}
	b, err := json.Marshal(rep.resp)
	if err != nil {
		return nil, err
	}
	return protocol.CapCallResponse{Response: b}, nil
}

func (h *FakeHost) handle(req protocol.Request) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.spend(req); err != nil {
		return nil, err
	}
	if req.Method != protocol.MethodHello && req.Method != protocol.MethodReportError && h.declared != "" {
		if err := protocol.MethodAllowedFor(req.Method, h.declared); err != nil {
			return nil, err
		}
	}
	switch req.Method {
	case protocol.MethodHello:
		var hr protocol.HelloRequest
		if err := decode(req, &hr); err != nil {
			return nil, err
		}
		if err := protocol.HostAPICompatible("^" + strings.TrimPrefix(hr.HostAPI, "^")); err != nil {
			return nil, err
		}
		if h.helloErr != "" {
			return nil, errors.New(h.helloErr)
		}
		h.hellos++
		h.declared = hr.HostAPI
		return protocol.HelloResponse{HostAPI: protocol.HostAPIString(), PluginID: h.id, Granted: h.granted, NodeID: "fake-node", TrinetraVersion: "fake", Scope: h.scope}, nil
	case protocol.MethodGetConfig:
		return h.cfg, nil
	case protocol.MethodSnapshot:
		return h.snapshot, nil
	case protocol.MethodFleetNodes:
		return h.fleet, nil
	case protocol.MethodContainers:
		return h.conts, nil
	case protocol.MethodContainerLogs:
		var r protocol.ContainerLogsRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		return h.contLogs[r.Name], nil
	case protocol.MethodSeries:
		var r protocol.SeriesRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if strings.HasPrefix(r.Metric, "plugin.") && !strings.HasPrefix(r.Metric, "plugin."+h.id+".") {
			return nil, fmt.Errorf("%w: %s may not read another plugin's series", protocol.ErrPermissionDenied, h.id)
		}
		if r.Node != "" && r.Node != protocol.SelfNodeID {
			if len(manifest.Missing(h.granted, []manifest.Permission{manifest.PermFleetRead})) > 0 {
				return nil, fmt.Errorf("%w: series of node %s needs fleet.read", protocol.ErrPermissionDenied, r.Node)
			}
			return h.nodeSer[r.Node+"\x00"+r.Metric], nil
		}
		return h.series[r.Metric], nil
	case protocol.MethodCapSeries:
		var r protocol.CapSeriesRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if reason, ok := h.capUnav[r.Capability]; ok {
			return nil, fmt.Errorf("%w: %s is not available: %s", protocol.ErrUnavailable, r.Capability, reason)
		}
		out := protocol.CapSeriesResponse{Series: map[string][]protocol.SeriesPoint{}, Truncated: h.capTrunc[r.Capability]}
		for k, pts := range h.capSeries[r.Capability] {
			if capMatch(r.Pattern, k) {
				out.Series[k] = pts
			}
		}
		return out, nil
	case protocol.MethodPing:
		var r protocol.PingRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if fn := h.pingFn; fn != nil {
			h.mu.Unlock()
			defer h.mu.Lock()
			return fn(r)
		}
		n := max(r.Count, 1)
		out := protocol.PingResponse{Addr: r.Host, Sent: n, Received: n, RTTMicros: make([]int64, n)}
		for i := range out.RTTMicros {
			out.RTTMicros[i] = 1000
		}
		return out, nil
	case protocol.MethodJobStatus:
		var r protocol.JobStatusRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		st, ok := h.jobs[r.ID]
		if !ok {
			return nil, protocol.ErrUnknownJob
		}
		return st, nil
	case protocol.MethodContainerAction:
		var r protocol.ContainerActionRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		h.contActs = append(h.contActs, r)
		if fn := h.contActFn; fn != nil {
			h.mu.Unlock()
			defer h.mu.Lock()
			return fn(r)
		}
		return protocol.ContainerActionResponse{}, nil
	case protocol.MethodDockerPrune:
		var r protocol.DockerPruneRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if fn := h.pruneFn; fn != nil {
			h.mu.Unlock()
			defer h.mu.Lock()
			return fn(r)
		}
		return protocol.DockerPruneResponse{}, nil
	case protocol.MethodComposeUpdate:
		var r protocol.ComposeUpdateRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if fn := h.updateFn; fn != nil {
			h.mu.Unlock()
			defer h.mu.Lock()
			return fn(r)
		}
		return protocol.ComposeUpdateResponse{}, nil
	case protocol.MethodProbe:
		var r protocol.ProbeRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		return h.probe(r)
	case protocol.MethodLogFiles:
		if h.logErr != "" {
			return nil, errors.New(h.logErr)
		}
		if err := h.throttled(); err != nil {
			return nil, err
		}
		out := protocol.LogFilesResponse{Files: []protocol.LogFileInfo{}, Truncated: h.logTrunc}
		for path, f := range h.logFiles {
			out.Files = append(out.Files, protocol.LogFileInfo{Path: path, Size: int64(len(f.data)), ModTime: 1, ID: f.id})
		}
		sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
		return out, nil
	case protocol.MethodReadLogFile:
		var r protocol.ReadLogFileRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if h.logErr != "" {
			return nil, errors.New(h.logErr)
		}
		if err := h.throttled(); err != nil {
			return nil, err
		}
		f, ok := h.logFiles[r.Path]
		if !ok {
			return nil, fmt.Errorf("%w: %s", protocol.ErrNoLogFile, r.Path)
		}
		size := int64(len(f.data))
		off := r.Offset
		if off < 0 {
			off = max(size+off, 0)
		}
		n := r.Max
		if n <= 0 {
			n = protocol.DefaultLogRead
		}
		n = min(n, protocol.MaxLogRead)
		data := []byte{}
		if off < size {
			data = append(data, f.data[off:min(off+int64(n), size)]...)
		}
		return protocol.ReadLogFileResponse{Data: data, Offset: off, Size: size, ID: f.id, EOF: off+int64(len(data)) >= size}, nil
	case protocol.MethodAlertHistory:
		var r protocol.AlertHistoryRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		limit := r.Limit
		if limit <= 0 {
			limit = protocol.DefaultAlertHistory
		}
		limit = min(limit, protocol.MaxAlertHistory)
		var out []protocol.AlertRecord
		for _, a := range h.history {
			if a.Time >= r.From && (r.To <= 0 || a.Time <= r.To) && len(out) < limit {
				out = append(out, a)
			}
		}
		return out, nil
	case protocol.MethodActiveAlerts:
		return h.active, nil
	case protocol.MethodReportError:
		var r protocol.ErrorReport
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		h.reports = append(h.reports, r)
	case protocol.MethodErrors:
		var q protocol.ErrorsQuery
		if err := decode(req, &q); err != nil {
			return nil, err
		}
		if err := h.needErrorsRead(); err != nil {
			return nil, err
		}
		return h.journalErrors(q), nil
	case protocol.MethodError:
		var r protocol.ErrorRequest
		if err := decode(req, &r); err != nil {
			return nil, err
		}
		if err := h.needErrorsRead(); err != nil {
			return nil, err
		}
		if !errIDRE.MatchString(r.ErrID) {
			return nil, fmt.Errorf("invalid error id %.40q", r.ErrID)
		}
		d, ok := h.errDetail[r.ErrID]
		if !ok {
			return nil, fmt.Errorf("no error with id %s", r.ErrID)
		}
		return d, nil
	case protocol.MethodReportStatus:
		var s protocol.StatusReport
		if err := decode(req, &s); err != nil {
			return nil, err
		}
		h.status = s
	case protocol.MethodLog:
		var e protocol.LogEntry
		if err := decode(req, &e); err != nil {
			return nil, err
		}
		h.logs = append(h.logs, e)
	case protocol.MethodPublishSeries:
		var p protocol.PublishRequest
		if err := decode(req, &p); err != nil {
			return nil, err
		}
		h.published = append(h.published, p)
		return h.gate(p), nil
	case protocol.MethodRaiseAlert:
		var a protocol.AlertRequest
		if err := decode(req, &a); err != nil {
			return nil, err
		}
		h.alerts = append(h.alerts, a)
	case protocol.MethodNotify:
		var n protocol.NotifyRequest
		if err := decode(req, &n); err != nil {
			return nil, err
		}
		if len(n.Body) > protocol.MaxNotifyBody {
			return nil, fmt.Errorf("notify body is larger than %d bytes", protocol.MaxNotifyBody)
		}
		h.notified = append(h.notified, n)
	case protocol.MethodResolveAlert:
		var a protocol.ResolveRequest
		if err := decode(req, &a); err != nil {
			return nil, err
		}
		h.resolved = append(h.resolved, a)
	default:
		return nil, errString("pluginsdktest: " + req.Method + " is not implemented by the fake host")
	}
	return struct{}{}, nil
}

// FakeTicket is the ticket Invoke gives a request whose action declares a ticketed permission.
const FakeTicket = "fake-ticket"

var probeInstanceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:+-]{0,127}$`)

var probeNameRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{2,40}$`)

type fakeProbe struct {
	out  []byte
	exit int
	err  error
}

// SetScope sets the scope Hello reports as granted.
func (h *FakeHost) SetScope(s manifest.Scope) {
	h.mu.Lock()
	h.scope = s
	h.mu.Unlock()
}

// SetManifest gives the fake the manifest whose actions Invoke consults for ticketed permissions.
func (h *FakeHost) SetManifest(m manifest.Manifest) {
	h.mu.Lock()
	h.manifest = m
	h.mu.Unlock()
}

// SetJob makes st available to JobStatus under st.ID.
func (h *FakeHost) SetJob(st protocol.JobStatus) {
	h.mu.Lock()
	if h.jobs == nil {
		h.jobs = map[string]protocol.JobStatus{}
	}
	h.jobs[st.ID] = st
	h.mu.Unlock()
}

// SetProbe sets what the probe name (and instance, when it has them) returns; an empty instance answers any listed one. Limits and root are simulated by passing err.
func (h *FakeHost) SetProbe(name, instance string, out []byte, exit int, err error) {
	h.mu.Lock()
	if h.probes == nil {
		h.probes = map[string]fakeProbe{}
	}
	h.probes[name+"\x00"+instance] = fakeProbe{out, exit, err}
	h.mu.Unlock()
}

// Tickets returns the tickets host calls arrived with, in order.
func (h *FakeHost) Tickets() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.tickets)
}

func (h *FakeHost) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// SetClock replaces the clock that expires tickets.
func (h *FakeHost) SetClock(f func() time.Time) {
	h.mu.Lock()
	h.now = f
	h.mu.Unlock()
}

type fakeTicket struct {
	perm         manifest.Permission
	verb, target string
	at           time.Time
}

func (h *FakeHost) gateAction(req *protocol.ActionRequest, r protocol.UIActionRequest, fill bool) error {
	decl, ok := h.manifest.ActionDecl(req.Action)
	if !ok {
		return nil
	}
	denied := func(f string, a ...any) error {
		return fmt.Errorf("%w: "+f, append([]any{protocol.ErrPermissionDenied}, a...)...)
	}
	need := decl.MinRole
	if need == "" {
		need = manifest.RoleViewer
	}
	if manifest.RoleRank(req.User.Role) < manifest.RoleRank(need) {
		return denied("action %s needs role %s", decl.ID, decl.MinRole)
	}
	if decl.Permission != "" && len(manifest.Missing(h.granted, []manifest.Permission{decl.Permission})) > 0 {
		return denied("action %s needs permission %s", decl.ID, decl.Permission)
	}
	if decl.Mutating && !req.Confirmed {
		return errors.New("confirmation required")
	}
	info := manifest.InfoOf(decl.Permission)
	if !info.Ticketed() {
		return nil
	}
	if req.User.Role != manifest.RoleAdmin || req.User.Name == "" {
		return denied("action %s needs an admin", decl.ID)
	}
	if n := req.User.Name; len(n) > 64 || !utf8.ValidString(n) || strings.IndexFunc(n, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return denied("action %s has a user name that is too long or has characters that are not printable", decl.ID)
	}
	if !req.Confirmed {
		return errors.New("confirmation required")
	}
	target := req.Context.Container
	if target == "" {
		target = req.Params["target"]
	}
	if target == "" || info.Targets == "" && req.Params["target"] == "" {
		target = "host"
	}
	if decl.Verb == "" {
		return denied("action %s cannot be authorised", decl.ID)
	}
	if fill {
		r.Permission, r.Verb, r.Target = decl.Permission, decl.Verb, target
	}
	if r.Permission != decl.Permission || r.Verb != decl.Verb || r.Target != target {
		return protocol.ErrActionMismatch
	}
	now := h.clock()
	granted, has := h.scope.Perms[decl.Permission]
	if !has || len(info.Verbs) > 0 && (!slices.Contains(info.Verbs, decl.Verb) || !granted.AllowsVerb(decl.Verb)) ||
		info.Targets != "" && target != "host" && !manifest.TargetMatch(granted.Targets, target, true) {
		return denied("action %s is outside what %s was granted", decl.ID, h.id)
	}
	if info.Tier == manifest.TierCritical {
		age := now.Sub(time.Unix(r.Reauth, 0))
		if r.Reauth <= 0 || age > protocol.ReauthWindow || age < -5*time.Second {
			return protocol.ErrReauthRequired
		}
		name := h.nodeName
		if name == "" {
			name = "test-host"
		}
		if r.TypedHost != name {
			return typedHostError(name)
		}
	}
	for k, t := range h.live {
		if now.Sub(t.at) > protocol.TicketTTL {
			delete(h.live, k)
		}
	}
	if h.live == nil {
		h.live = map[string]fakeTicket{}
	}
	tok := FakeTicket
	for h.ticketSeq++; h.live[tok].verb != ""; h.ticketSeq++ {
		tok = fmt.Sprintf("%s-%d", FakeTicket, h.ticketSeq)
	}
	h.live[tok] = fakeTicket{decl.Permission, decl.Verb, target, now}
	req.Ticket = tok
	return nil
}

// brokerCalls maps each broker method to the permission, verb and target of a call, which spend re-checks as the real broker does.
var brokerCalls = map[string]func(params json.RawMessage) (perm manifest.Permission, verb, target string, err error){
	protocol.MethodContainerAction: func(params json.RawMessage) (manifest.Permission, string, string, error) {
		var r protocol.ContainerActionRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return manifest.PermDockerControl, "", "", err
		}
		return manifest.PermDockerControl, r.Verb, r.Name, containerActionShape(r)
	},
	protocol.MethodDockerPrune: func(params json.RawMessage) (manifest.Permission, string, string, error) {
		var r protocol.DockerPruneRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return manifest.PermDockerPrune, "", "", err
		}
		if !slices.Contains(manifest.InfoOf(manifest.PermDockerPrune).Verbs, r.What) {
			return manifest.PermDockerPrune, r.What, "host", fmt.Errorf("%w: unknown prune %.40q", protocol.ErrPermissionDenied, r.What)
		}
		return manifest.PermDockerPrune, r.What, "host", nil
	},
	protocol.MethodComposeUpdate: func(params json.RawMessage) (manifest.Permission, string, string, error) {
		var r protocol.ComposeUpdateRequest
		if err := json.Unmarshal(params, &r); err != nil {
			return manifest.PermDockerUpdate, "", "", err
		}
		if !composeProjectRE.MatchString(r.Project) {
			return manifest.PermDockerUpdate, "update", r.Project, fmt.Errorf("%w: %.40q is not a Compose project this plugin may update", protocol.ErrPermissionDenied, r.Project)
		}
		return manifest.PermDockerUpdate, "update", r.Project, nil
	},
}

var errIDRE = regexp.MustCompile(`^[0-9a-f]{12}$`)

var composeProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var containerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func containerActionShape(r protocol.ContainerActionRequest) error {
	job := r.Verb == "stop" || r.Verb == "restart"
	switch {
	case !slices.Contains(manifest.InfoOf(manifest.PermDockerControl).Verbs, r.Verb):
		return fmt.Errorf("%w: unknown container verb %.40q", protocol.ErrPermissionDenied, r.Verb)
	case r.TimeoutS < 0 || r.TimeoutS > protocol.MaxStopTimeoutS:
		return fmt.Errorf("%w: timeout_s must be 0 to %d", protocol.ErrPermissionDenied, protocol.MaxStopTimeoutS)
	case r.TimeoutS != 0 && !job:
		return fmt.Errorf("%w: timeout_s applies only to stop and restart", protocol.ErrPermissionDenied)
	case !containerNameRE.MatchString(r.Name):
		return fmt.Errorf("%w: %.40q is not a container this plugin may control", protocol.ErrPermissionDenied, r.Name)
	}
	return nil
}

// spend records a call's ticket; a broker call must also be within the grant and hold an admin's click or an unattended grant, as in the real broker.
func (h *FakeHost) spend(req protocol.Request) error {
	var t struct {
		Ticket string `json:"ticket"`
	}
	if len(req.Params) > 0 && json.Unmarshal(req.Params, &t) == nil && t.Ticket != "" {
		h.tickets = append(h.tickets, t.Ticket)
	}
	row, ok := brokerCalls[req.Method]
	if !ok {
		return nil
	}
	params := req.Params
	if len(params) == 0 {
		params = []byte("{}")
	}
	perm, verb, target, err := row(params)
	if err != nil {
		return err
	}
	lt, found := h.live[t.Ticket]
	if t.Ticket != "" {
		delete(h.live, t.Ticket)
	}
	denied := func(f string, a ...any) error {
		return fmt.Errorf("%w: "+f, append([]any{protocol.ErrPermissionDenied}, a...)...)
	}
	info := manifest.InfoOf(perm)
	granted, has := h.scope.Perms[perm]
	if len(manifest.Missing(h.granted, []manifest.Permission{perm})) > 0 || !has {
		return denied("%s is not granted to %s", perm, h.id)
	}
	if len(info.Verbs) > 0 && !granted.AllowsVerb(verb) {
		return denied("%s %q is outside this plugin's grant", perm, verb)
	}
	if t.Ticket != "" {
		if !found || h.clock().Sub(lt.at) > protocol.TicketTTL || lt.perm != perm || lt.verb != verb || lt.target != target {
			return fmt.Errorf("%w: expired, spent or issued for another action", protocol.ErrTicket)
		}
	} else if !granted.Unattended || info.Mode != manifest.ModeInteractiveOrUnattended {
		return denied("%s needs an admin's click; this plugin was not granted unattended use", perm)
	}
	if info.Targets != "" && !manifest.TargetMatch(granted.Targets, target, h.labelled(target)) {
		switch perm {
		case manifest.PermDockerControl:
			return denied("%s is not a container this plugin may control", target)
		case manifest.PermDockerUpdate:
			return denied("%s is not a Compose project this plugin may update", target)
		}
		return denied("%s is not among the %s this plugin was granted", target, info.Targets)
	}
	return nil
}

func (h *FakeHost) labelled(name string) bool {
	for _, c := range h.conts {
		if c.Name == name && c.Labels["trinetra.control"] == "true" {
			return true
		}
	}
	return false
}

// SetContainerAction sets what Plugin.ContainerAction returns once the call passes the broker's checks.
func (h *FakeHost) SetContainerAction(fn func(protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error)) {
	h.mu.Lock()
	h.contActFn = fn
	h.mu.Unlock()
}

// SetDockerPrune sets what Plugin.DockerPrune returns once the call passes the broker's checks.
func (h *FakeHost) SetDockerPrune(fn func(protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error)) {
	h.mu.Lock()
	h.pruneFn = fn
	h.mu.Unlock()
}

// SetComposeUpdate sets what Plugin.ComposeUpdate returns once the call passes the broker's checks.
func (h *FakeHost) SetComposeUpdate(fn func(protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error)) {
	h.mu.Lock()
	h.updateFn = fn
	h.mu.Unlock()
}

// ContainerActions returns the container actions that passed the broker's checks, in order.
func (h *FakeHost) ContainerActions() []protocol.ContainerActionRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.contActs)
}

func (h *FakeHost) probe(r protocol.ProbeRequest) (protocol.ProbeResponse, error) {
	perm, mapped := protocol.ProbePerm[r.Name]
	if !probeNameRE.MatchString(r.Name) {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: invalid probe name", protocol.ErrPermissionDenied)
	}
	listed := false
	for k := range h.probes {
		listed = listed || strings.HasPrefix(k, r.Name+"\x00")
	}
	if !listed || !mapped {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: unknown probe %q", protocol.ErrPermissionDenied, r.Name)
	}
	if len(manifest.Missing(h.granted, []manifest.Permission{perm})) > 0 {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: probe %s needs %s", protocol.ErrPermissionDenied, r.Name, perm)
	}
	p, ok := h.probes[r.Name+"\x00"+r.Instance]
	if r.Instance != "" && !probeInstanceRE.MatchString(r.Instance) {
		ok = false
	} else if !ok && r.Instance != "" {
		p, ok = h.probes[r.Name+"\x00"]
	}
	if !ok {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: %s", protocol.ErrProbeInstance, r.Name)
	}
	if p.err != nil {
		return protocol.ProbeResponse{}, p.err
	}
	out := protocol.ProbeResponse{Output: p.out, ExitCode: p.exit, At: time.Now().Unix()}
	if len(out.Output) > protocol.DefaultProbeOutput {
		out.Output, out.Truncated = out.Output[:protocol.DefaultProbeOutput], true
	}
	return out, nil
}

type typedHostError string

func (e typedHostError) Error() string {
	return fmt.Sprintf("type the host name %q to confirm", string(e))
}
func (e typedHostError) Is(t error) bool { return t == protocol.ErrTypedHost }

// SetNodeName sets the host name a critical action's typed confirmation must match (default "test-host").
func (h *FakeHost) SetNodeName(n string) {
	h.mu.Lock()
	h.nodeName = n
	h.mu.Unlock()
}

// ValidateConfig fills schema defaults into values, refuses what the schema rejects as the daemon does, then calls the plugin's ValidateConfig handler.
func (h *FakeHost) ValidateConfig(values map[string]any) (protocol.ValidateConfigResult, error) {
	h.mu.Lock()
	schema := h.manifest.ConfigSchema
	h.mu.Unlock()
	full := manifest.WithDefaults(schema, encode(h.t, values))
	if ferrs := manifest.ValidateValues(schema, full); len(ferrs) > 0 {
		return protocol.ValidateConfigResult{Errors: ferrs}, nil
	}
	req := protocol.ValidateConfigRequest{Values: full}
	var out protocol.ValidateConfigResult
	err := h.Call(protocol.CallValidateConfig, req, &out)
	return out, err
}

// ErrorReports returns the Plugin.ReportError reports received, in order.
func (h *FakeHost) ErrorReports() []protocol.ErrorReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reports)
}

// SetJournalErrors sets the groups Plugin.Errors filters by Since, Component (the name or a prefix ending at ":", as the host does) and Limit, and the details Plugin.Error returns by err_id; the fake has no read rate limit.
func (h *FakeHost) SetJournalErrors(resp protocol.ErrorsResponse, details map[string]protocol.ErrorDetail) {
	h.mu.Lock()
	h.errResp, h.errDetail = resp, details
	h.mu.Unlock()
}

// RefuseMethod makes the fake host answer method with "unknown method", as a daemon older than the method does.
func (h *FakeHost) RefuseMethod(method string) {
	h.mu.Lock()
	if h.refused == nil {
		h.refused = map[string]bool{}
	}
	h.refused[method] = true
	h.mu.Unlock()
}

func (h *FakeHost) needErrorsRead() error {
	if len(manifest.Missing(h.granted, []manifest.Permission{manifest.PermErrorsRead})) > 0 {
		return fmt.Errorf("%w: %s lacks %s", protocol.ErrPermissionDenied, h.id, manifest.PermErrorsRead)
	}
	return nil
}

func (h *FakeHost) journalErrors(q protocol.ErrorsQuery) protocol.ErrorsResponse {
	limit := q.Limit
	if limit <= 0 || limit > protocol.MaxErrorGroups {
		limit = protocol.MaxErrorGroups
	}
	out := protocol.ErrorsResponse{Groups: []protocol.ErrorGroup{}, Truncated: h.errResp.Truncated, Env: h.errResp.Env}
	for _, g := range h.errResp.Groups {
		if g.Last < q.Since || q.Component != "" && g.Component != q.Component && !strings.HasPrefix(g.Component, q.Component+":") {
			continue
		}
		if len(out.Groups) == limit {
			out.Truncated = true
			break
		}
		out.Groups = append(out.Groups, g)
	}
	return out
}

func (h *FakeHost) checkLinkWidget(l *protocol.LinkWidget) error {
	if l == nil || len(l.Links) == 0 || len(l.Links) > protocol.MaxLinksPerWidget {
		return fmt.Errorf("a link widget needs 1 to %d links", protocol.MaxLinksPerWidget)
	}
	for _, k := range l.Links {
		if len(k.Label) == 0 || len(k.Label) > protocol.MaxLinkLabel {
			return fmt.Errorf("a link label must be 1 to %d bytes", protocol.MaxLinkLabel)
		}
		if err := h.checkLinkURL(k.URL); err != nil {
			return fmt.Errorf("link %.40q: %w", k.URL, err)
		}
	}
	return nil
}

func (h *FakeHost) checkLinkURL(raw string) error {
	if strings.HasPrefix(raw, protocol.RefScheme) {
		ref, err := protocol.ParseRef(raw)
		if err != nil {
			return err
		}
		h.mu.Lock()
		m := h.manifest
		h.mu.Unlock()
		if ref.Kind == protocol.RefPage && m.ID != "" {
			if _, ok := m.SlotDecl(manifest.SlotNavPage, ref.ID); !ok {
				return fmt.Errorf("page %s is not a declared nav.page", ref.ID)
			}
		}
		return nil
	}
	if len(raw) > protocol.MaxLinkURL {
		return fmt.Errorf("a link URL must be at most %d bytes", protocol.MaxLinkURL)
	}
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("a link URL may not hold a space or control character")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(raw, "https:") || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("a link URL must be https with a host and no user info")
	}
	return nil
}
