package control

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeHost struct {
	capPoints int
	capWait   chan error
	mu        sync.Mutex
	logs      []protocol.LogEntry
	ids       []string
	configs   []protocol.ConfigResponse
}

func (h *fakeHost) Hello(id string, r protocol.HelloRequest) (protocol.HelloResponse, error) {
	return protocol.HelloResponse{PluginID: id, HostAPI: r.HostAPI}, nil
}
func (h *fakeHost) GetConfig(id string) (protocol.ConfigResponse, error) {
	return protocol.ConfigResponse{Revision: 1}, nil
}
func (h *fakeHost) WatchConfig(ctx context.Context, id string) (<-chan protocol.ConfigResponse, error) {
	ch := make(chan protocol.ConfigResponse, len(h.configs))
	for _, c := range h.configs {
		ch <- c
	}
	close(ch)
	return ch, nil
}
func (h *fakeHost) ReportStatus(id string, r protocol.StatusReport) error { return nil }
func (h *fakeHost) Log(id string, e protocol.LogEntry) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids = append(h.ids, id)
	h.logs = append(h.logs, e)
	return nil
}
func (h *fakeHost) PublishSeries(id string, r protocol.PublishRequest) (protocol.PublishResponse, error) {
	return protocol.PublishResponse{Accepted: len(r.Metrics)}, nil
}
func (h *fakeHost) RaiseAlert(id string, r protocol.AlertRequest) error     { return nil }
func (h *fakeHost) ResolveAlert(id string, r protocol.ResolveRequest) error { return nil }
func (h *fakeHost) Snapshot(id string) (protocol.DashboardView, error) {
	return protocol.DashboardView{}, nil
}
func (h *fakeHost) Series(id string, r protocol.SeriesRequest) ([]protocol.SeriesPoint, error) {
	return nil, nil
}
func (h *fakeHost) ActiveAlerts(id string) ([]protocol.AlertRecord, error) { return nil, nil }
func (h *fakeHost) Containers(id string) ([]protocol.ContainerView, error) { return nil, nil }
func (h *fakeHost) ContainerLogs(id string, r protocol.ContainerLogsRequest) (string, error) {
	return "", nil
}
func (h *fakeHost) AlertHistory(id string, r protocol.AlertHistoryRequest) ([]protocol.AlertRecord, error) {
	return nil, nil
}
func (h *fakeHost) FleetNodes(id string) ([]protocol.NodeSummary, error)     { return nil, nil }
func (h *fakeHost) NotifyChannels(id string, r protocol.NotifyRequest) error { return nil }
func (h *fakeHost) CapSeries(id string, r protocol.CapSeriesRequest) (protocol.CapSeriesResponse, error) {
	return protocol.CapSeriesResponse{Series: map[string][]protocol.SeriesPoint{"s": make([]protocol.SeriesPoint, h.capPoints)}}, nil
}

func (h *fakeHost) CallCapability(ctx context.Context, id string, r protocol.CapCallRequest) (protocol.CapCallResponse, error) {
	if h.capWait != nil {
		select {
		case <-ctx.Done():
			h.capWait <- ctx.Err()
		case <-time.After(5 * time.Second):
			h.capWait <- nil
		}
		return protocol.CapCallResponse{}, ctx.Err()
	}
	return protocol.CapCallResponse{Response: r.Request}, nil
}

func (h *fakeHost) Ping(id string, r protocol.PingRequest) (protocol.PingResponse, error) {
	return protocol.PingResponse{Addr: r.Host, Sent: 1, Received: 1, RTTMicros: []int64{250}}, nil
}

func (h *fakeHost) LogFiles(id string) (protocol.LogFilesResponse, error) {
	return protocol.LogFilesResponse{Files: []protocol.LogFileInfo{{Path: "/var/log/a.log", ID: "1:2"}}}, nil
}

func (h *fakeHost) ReadLogFile(id string, r protocol.ReadLogFileRequest) (protocol.ReadLogFileResponse, error) {
	return protocol.ReadLogFileResponse{Data: []byte(r.Path), Offset: r.Offset, ID: id}, nil
}
func (h *fakeHost) Probe(id string, r protocol.ProbeRequest) (protocol.ProbeResponse, error) {
	return protocol.ProbeResponse{Output: []byte(r.Name)}, nil
}

var _ plugin.Host = (*fakeHost)(nil)

func TestPluginHostRoutesWithAuthenticatedID(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	env, ok := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if !ok {
		t.Fatal("rejected")
	}
	r := env.call(t, 1, protocol.MethodLog, protocol.LogEntry{Level: "info", Message: "hi"}, "")
	if !r.OK || len(h.ids) != 1 || h.ids[0] != "alpha" || h.logs[0].Message != "hi" {
		t.Fatalf("resp=%+v ids=%v logs=%v", r, h.ids, h.logs)
	}
}

func TestPluginHostUnavailableWithoutHost(t *testing.T) {
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	env, _ := dialAuth(t, &fakeAPI{}, nil, tk, "tok")
	r := env.call(t, 1, protocol.MethodGetConfig, struct{}{}, "")
	if r.OK || r.Error != protocol.ErrUnavailable.Error() {
		t.Fatalf("got %+v", r)
	}
}

func TestWatchConfigStreams(t *testing.T) {
	h := &fakeHost{configs: []protocol.ConfigResponse{{Revision: 2}, {Revision: 3}}}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if r := env.call(t, 9, protocol.MethodWatchConfig, struct{}{}, ""); !r.OK || r.ID != 9 {
		t.Fatalf("ack %+v", r)
	}
	for _, want := range []int64{2, 3} {
		var f response
		if err := readFrame(env.r, &f); err != nil {
			t.Fatal(err)
		}
		var c protocol.ConfigResponse
		if f.ID != protocol.StreamID || json.Unmarshal(f.Result, &c) != nil || c.Revision != want {
			t.Fatalf("frame %+v cfg %+v", f, c)
		}
	}
}

func TestOversizedPluginReplyBecomesError(t *testing.T) {
	h := &fakeHost{capPoints: 40000}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	env, ok := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if !ok {
		t.Fatal("rejected")
	}
	r := env.call(t, 1, protocol.MethodCapSeries, protocol.CapSeriesRequest{Capability: "checks@1", Pattern: "x"}, "")
	if r.OK || !strings.Contains(r.Error, protocol.ErrTooLarge.Error()) || reconstructWireErr(r.Error) == nil {
		t.Fatalf("%+v", r.OK)
	}
	h.capPoints = 1
	if r := env.call(t, 2, protocol.MethodCapSeries, protocol.CapSeriesRequest{}, ""); !r.OK {
		t.Fatalf("connection unusable after refusal: %s", r.Error)
	}
}

func TestPingDispatchIsGatedByNetICMP(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("without", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	tk.Set("with", Grant{PluginID: "beta", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermNetICMP})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "without")
	if r := env.call(t, 1, protocol.MethodPing, protocol.PingRequest{Host: "127.0.0.1"}, ""); r.OK {
		t.Fatal("Ping dispatched without net.icmp")
	}
	env, _ = dialAuth(t, &fakeAPI{}, h, tk, "with")
	r := env.call(t, 1, protocol.MethodPing, protocol.PingRequest{Host: "127.0.0.1"}, "")
	var resp protocol.PingResponse
	if !r.OK || json.Unmarshal(r.Result, &resp) != nil || resp.Addr != "127.0.0.1" || len(resp.RTTMicros) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestLogFilesDispatchIsGatedByLogsFiles(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("without", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods(nil)})
	tk.Set("with", Grant{PluginID: "beta", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermLogsFiles})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "without")
	if r := env.call(t, 1, protocol.MethodLogFiles, struct{}{}, ""); r.OK {
		t.Fatal("LogFiles dispatched without logs.files")
	}
	if r := env.call(t, 2, protocol.MethodReadLogFile, protocol.ReadLogFileRequest{Path: "/var/log/a.log"}, ""); r.OK {
		t.Fatal("ReadLogFile dispatched without logs.files")
	}
	env, _ = dialAuth(t, &fakeAPI{}, h, tk, "with")
	var list protocol.LogFilesResponse
	r := env.call(t, 1, protocol.MethodLogFiles, struct{}{}, "")
	if !r.OK || json.Unmarshal(r.Result, &list) != nil || len(list.Files) != 1 {
		t.Fatalf("%+v", r)
	}
	var read protocol.ReadLogFileResponse
	r = env.call(t, 2, protocol.MethodReadLogFile, protocol.ReadLogFileRequest{Path: "/var/log/a.log", Offset: 7}, "")
	if !r.OK || json.Unmarshal(r.Result, &read) != nil || string(read.Data) != "/var/log/a.log" || read.Offset != 7 || read.ID != "beta" {
		t.Fatalf("%+v", r)
	}
}

func TestCallCapabilityEndsWhenTheConsumerHangsUp(t *testing.T) {
	h := &fakeHost{capWait: make(chan error, 1)}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermMetricsRead})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	raw, _ := json.Marshal(protocol.CapCallRequest{Capability: "checks@1", Method: "list"})
	if err := writeFrame(env.conn, request{ID: 1, Method: protocol.MethodCallCapability, Params: raw}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	env.conn.Close()
	if err := <-h.capWait; err == nil {
		t.Fatal("the provider call outlived the consumer's connection")
	}
}

func (h *fakeHost) JobStatus(id string, r protocol.JobStatusRequest) (protocol.JobStatus, error) {
	return protocol.JobStatus{ID: r.ID, State: protocol.JobOK}, nil
}

func (h *fakeHost) ContainerAction(id string, r protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error) {
	return protocol.ContainerActionResponse{Job: id + "/" + r.Verb + "/" + r.Name + "/" + r.Ticket}, nil
}

func TestContainerActionDispatch(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerControl})})
	tk.Set("ro", Grant{PluginID: "beta", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerRead})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	r := env.call(t, 1, protocol.MethodContainerAction, protocol.ContainerActionRequest{Name: "web", Verb: "stop", Ticket: "tk"}, "")
	var out protocol.ContainerActionResponse
	if !r.OK || json.Unmarshal(r.Result, &out) != nil || out.Job != "alpha/stop/web/tk" {
		t.Fatalf("%+v", r)
	}
	ro, _ := dialAuth(t, &fakeAPI{}, h, tk, "ro")
	if r := ro.call(t, 1, protocol.MethodContainerAction, protocol.ContainerActionRequest{Name: "web", Verb: "stop"}, ""); r.OK {
		t.Fatalf("docker.read reached ContainerAction: %+v", r)
	}
}

func (h *fakeHost) DockerPrune(id string, r protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error) {
	return protocol.DockerPruneResponse{Job: id + "/" + r.What + "/" + r.Ticket}, nil
}

func TestDockerPruneDispatch(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerPrune})})
	tk.Set("ctl", Grant{PluginID: "beta", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerControl, manifest.PermDockerRead})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	r := env.call(t, 1, protocol.MethodDockerPrune, protocol.DockerPruneRequest{What: "dangling", Ticket: "tk"}, "")
	var out protocol.DockerPruneResponse
	if !r.OK || json.Unmarshal(r.Result, &out) != nil || out.Job != "alpha/dangling/tk" {
		t.Fatalf("%+v", r)
	}
	ctl, _ := dialAuth(t, &fakeAPI{}, h, tk, "ctl")
	if r := ctl.call(t, 1, protocol.MethodDockerPrune, protocol.DockerPruneRequest{What: "dangling"}, ""); r.OK {
		t.Fatalf("docker.control reached DockerPrune: %+v", r)
	}
}

func (h *fakeHost) ComposeUpdate(id string, r protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error) {
	return protocol.ComposeUpdateResponse{Job: id + "/" + r.Project + "/" + r.Ticket}, nil
}

func TestComposeUpdateDispatch(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerUpdate})})
	tk.Set("ctl", Grant{PluginID: "beta", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermDockerControl, manifest.PermDockerPrune, manifest.PermDockerRead})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	r := env.call(t, 1, protocol.MethodComposeUpdate, protocol.ComposeUpdateRequest{Project: "shop", Ticket: "tk"}, "")
	var out protocol.ComposeUpdateResponse
	if !r.OK || json.Unmarshal(r.Result, &out) != nil || out.Job != "alpha/shop/tk" {
		t.Fatalf("%+v", r)
	}
	ctl, _ := dialAuth(t, &fakeAPI{}, h, tk, "ctl")
	if r := ctl.call(t, 1, protocol.MethodComposeUpdate, protocol.ComposeUpdateRequest{Project: "shop"}, ""); r.OK {
		t.Fatalf("docker.control and docker.prune reached ComposeUpdate: %+v", r)
	}
}

func (h *fakeHost) ReportError(id string, r protocol.ErrorReport) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids = append(h.ids, id+"/"+r.Message)
	return nil
}

func (h *fakeHost) Errors(id string, q protocol.ErrorsQuery) (protocol.ErrorsResponse, error) {
	return protocol.ErrorsResponse{Groups: []protocol.ErrorGroup{{ErrID: id + "/" + q.Component}}}, nil
}

func (h *fakeHost) Error(id string, r protocol.ErrorRequest) (protocol.ErrorDetail, error) {
	return protocol.ErrorDetail{ErrorGroup: protocol.ErrorGroup{ErrID: id + "/" + r.ErrID}}, nil
}

func TestErrorMethodsDispatch(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: protocol.AllowedMethods([]manifest.Permission{manifest.PermErrorsRead})})
	tk.Set("none", Grant{PluginID: "beta", Methods: protocol.AllowedMethods(nil)})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	r := env.call(t, 1, protocol.MethodErrors, protocol.ErrorsQuery{Component: "daemon"}, "")
	var groups protocol.ErrorsResponse
	if !r.OK || json.Unmarshal(r.Result, &groups) != nil || len(groups.Groups) != 1 || groups.Groups[0].ErrID != "alpha/daemon" {
		t.Fatalf("%+v", r)
	}
	r = env.call(t, 2, protocol.MethodError, protocol.ErrorRequest{ErrID: "e1"}, "")
	var d protocol.ErrorDetail
	if !r.OK || json.Unmarshal(r.Result, &d) != nil || d.ErrID != "alpha/e1" {
		t.Fatalf("%+v", r)
	}
	none, _ := dialAuth(t, &fakeAPI{}, h, tk, "none")
	if r := none.call(t, 1, protocol.MethodErrors, protocol.ErrorsQuery{}, ""); r.OK {
		t.Fatalf("Errors without errors.read: %+v", r)
	}
	if r := none.call(t, 2, protocol.MethodError, protocol.ErrorRequest{ErrID: "e1"}, ""); r.OK {
		t.Fatalf("Error without errors.read: %+v", r)
	}
	if r := none.call(t, 3, protocol.MethodReportError, protocol.ErrorReport{Message: "boom"}, ""); !r.OK {
		t.Fatalf("ReportError: %+v", r)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.ids) == 0 || h.ids[len(h.ids)-1] != "beta/boom" {
		t.Fatalf("%v", h.ids)
	}
}
