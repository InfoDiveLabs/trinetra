package control

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

type fakeHost struct {
	capPoints int
	capWait   chan error
	mu        sync.Mutex
	logs      []plugin.LogEntry
	ids       []string
	configs   []plugin.ConfigResponse
}

func (h *fakeHost) Hello(id string, r plugin.HelloRequest) (plugin.HelloResponse, error) {
	return plugin.HelloResponse{PluginID: id, HostAPI: r.HostAPI}, nil
}
func (h *fakeHost) GetConfig(id string) (plugin.ConfigResponse, error) {
	return plugin.ConfigResponse{Revision: 1}, nil
}
func (h *fakeHost) WatchConfig(ctx context.Context, id string) (<-chan plugin.ConfigResponse, error) {
	ch := make(chan plugin.ConfigResponse, len(h.configs))
	for _, c := range h.configs {
		ch <- c
	}
	close(ch)
	return ch, nil
}
func (h *fakeHost) ReportStatus(id string, r plugin.StatusReport) error { return nil }
func (h *fakeHost) Log(id string, e plugin.LogEntry) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids = append(h.ids, id)
	h.logs = append(h.logs, e)
	return nil
}
func (h *fakeHost) PublishSeries(id string, r plugin.PublishRequest) (plugin.PublishResponse, error) {
	return plugin.PublishResponse{Accepted: len(r.Metrics)}, nil
}
func (h *fakeHost) RaiseAlert(id string, r plugin.AlertRequest) error     { return nil }
func (h *fakeHost) ResolveAlert(id string, r plugin.ResolveRequest) error { return nil }
func (h *fakeHost) Snapshot(id string) (core.DashboardView, error)        { return core.DashboardView{}, nil }
func (h *fakeHost) Series(id string, r plugin.SeriesRequest) ([]core.SeriesPoint, error) {
	return nil, nil
}
func (h *fakeHost) ActiveAlerts(id string) ([]core.AlertRecord, error) { return nil, nil }
func (h *fakeHost) Containers(id string) ([]core.ContainerView, error) { return nil, nil }
func (h *fakeHost) ContainerLogs(id string, r plugin.ContainerLogsRequest) (string, error) {
	return "", nil
}
func (h *fakeHost) AlertHistory(id string, r plugin.AlertHistoryRequest) ([]core.AlertRecord, error) {
	return nil, nil
}
func (h *fakeHost) FleetNodes(id string) ([]core.NodeSummary, error)       { return nil, nil }
func (h *fakeHost) NotifyChannels(id string, r plugin.NotifyRequest) error { return nil }
func (h *fakeHost) CapSeries(id string, r plugin.CapSeriesRequest) (plugin.CapSeriesResponse, error) {
	return plugin.CapSeriesResponse{Series: map[string][]core.SeriesPoint{"s": make([]core.SeriesPoint, h.capPoints)}}, nil
}

func (h *fakeHost) CallCapability(ctx context.Context, id string, r plugin.CapCallRequest) (plugin.CapCallResponse, error) {
	if h.capWait != nil {
		select {
		case <-ctx.Done():
			h.capWait <- ctx.Err()
		case <-time.After(5 * time.Second):
			h.capWait <- nil
		}
		return plugin.CapCallResponse{}, ctx.Err()
	}
	return plugin.CapCallResponse{Response: r.Request}, nil
}

func (h *fakeHost) Ping(id string, r plugin.PingRequest) (plugin.PingResponse, error) {
	return plugin.PingResponse{Addr: r.Host, Sent: 1, Received: 1, RTTMicros: []int64{250}}, nil
}

func (h *fakeHost) LogFiles(id string) (plugin.LogFilesResponse, error) {
	return plugin.LogFilesResponse{Files: []plugin.LogFileInfo{{Path: "/var/log/a.log", ID: "1:2"}}}, nil
}

func (h *fakeHost) ReadLogFile(id string, r plugin.ReadLogFileRequest) (plugin.ReadLogFileResponse, error) {
	return plugin.ReadLogFileResponse{Data: []byte(r.Path), Offset: r.Offset, ID: id}, nil
}
func (h *fakeHost) Probe(id string, r plugin.ProbeRequest) (plugin.ProbeResponse, error) {
	return plugin.ProbeResponse{Output: []byte(r.Name)}, nil
}

var _ plugin.Host = (*fakeHost)(nil)

func TestPluginHostRoutesWithAuthenticatedID(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	env, ok := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if !ok {
		t.Fatal("rejected")
	}
	r := env.call(t, 1, plugin.MethodLog, plugin.LogEntry{Level: "info", Message: "hi"}, "")
	if !r.OK || len(h.ids) != 1 || h.ids[0] != "alpha" || h.logs[0].Message != "hi" {
		t.Fatalf("resp=%+v ids=%v logs=%v", r, h.ids, h.logs)
	}
}

func TestPluginHostUnavailableWithoutHost(t *testing.T) {
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	env, _ := dialAuth(t, &fakeAPI{}, nil, tk, "tok")
	r := env.call(t, 1, plugin.MethodGetConfig, struct{}{}, "")
	if r.OK || r.Error != plugin.ErrUnavailable.Error() {
		t.Fatalf("got %+v", r)
	}
}

func TestWatchConfigStreams(t *testing.T) {
	h := &fakeHost{configs: []plugin.ConfigResponse{{Revision: 2}, {Revision: 3}}}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if r := env.call(t, 9, plugin.MethodWatchConfig, struct{}{}, ""); !r.OK || r.ID != 9 {
		t.Fatalf("ack %+v", r)
	}
	for _, want := range []int64{2, 3} {
		var f response
		if err := readFrame(env.r, &f); err != nil {
			t.Fatal(err)
		}
		var c plugin.ConfigResponse
		if f.ID != plugin.StreamID || json.Unmarshal(f.Result, &c) != nil || c.Revision != want {
			t.Fatalf("frame %+v cfg %+v", f, c)
		}
	}
}

func TestOversizedPluginReplyBecomesError(t *testing.T) {
	h := &fakeHost{capPoints: 40000}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	env, ok := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	if !ok {
		t.Fatal("rejected")
	}
	r := env.call(t, 1, plugin.MethodCapSeries, plugin.CapSeriesRequest{Capability: "checks@1", Pattern: "x"}, "")
	if r.OK || !strings.Contains(r.Error, plugin.ErrTooLarge.Error()) || reconstructWireErr(r.Error) == nil {
		t.Fatalf("%+v", r.OK)
	}
	h.capPoints = 1
	if r := env.call(t, 2, plugin.MethodCapSeries, plugin.CapSeriesRequest{}, ""); !r.OK {
		t.Fatalf("connection unusable after refusal: %s", r.Error)
	}
}

func TestPingDispatchIsGatedByNetICMP(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("without", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	tk.Set("with", Grant{PluginID: "beta", Methods: plugin.AllowedMethods([]plugin.Permission{plugin.PermNetICMP})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "without")
	if r := env.call(t, 1, plugin.MethodPing, plugin.PingRequest{Host: "127.0.0.1"}, ""); r.OK {
		t.Fatal("Ping dispatched without net.icmp")
	}
	env, _ = dialAuth(t, &fakeAPI{}, h, tk, "with")
	r := env.call(t, 1, plugin.MethodPing, plugin.PingRequest{Host: "127.0.0.1"}, "")
	var resp plugin.PingResponse
	if !r.OK || json.Unmarshal(r.Result, &resp) != nil || resp.Addr != "127.0.0.1" || len(resp.RTTMicros) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestLogFilesDispatchIsGatedByLogsFiles(t *testing.T) {
	h := &fakeHost{}
	tk := NewTokens()
	tk.Set("without", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods(nil)})
	tk.Set("with", Grant{PluginID: "beta", Methods: plugin.AllowedMethods([]plugin.Permission{plugin.PermLogsFiles})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "without")
	if r := env.call(t, 1, plugin.MethodLogFiles, struct{}{}, ""); r.OK {
		t.Fatal("LogFiles dispatched without logs.files")
	}
	if r := env.call(t, 2, plugin.MethodReadLogFile, plugin.ReadLogFileRequest{Path: "/var/log/a.log"}, ""); r.OK {
		t.Fatal("ReadLogFile dispatched without logs.files")
	}
	env, _ = dialAuth(t, &fakeAPI{}, h, tk, "with")
	var list plugin.LogFilesResponse
	r := env.call(t, 1, plugin.MethodLogFiles, struct{}{}, "")
	if !r.OK || json.Unmarshal(r.Result, &list) != nil || len(list.Files) != 1 {
		t.Fatalf("%+v", r)
	}
	var read plugin.ReadLogFileResponse
	r = env.call(t, 2, plugin.MethodReadLogFile, plugin.ReadLogFileRequest{Path: "/var/log/a.log", Offset: 7}, "")
	if !r.OK || json.Unmarshal(r.Result, &read) != nil || string(read.Data) != "/var/log/a.log" || read.Offset != 7 || read.ID != "beta" {
		t.Fatalf("%+v", r)
	}
}

func TestCallCapabilityEndsWhenTheConsumerHangsUp(t *testing.T) {
	h := &fakeHost{capWait: make(chan error, 1)}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "alpha", Methods: plugin.AllowedMethods([]plugin.Permission{plugin.PermMetricsRead})})
	env, _ := dialAuth(t, &fakeAPI{}, h, tk, "tok")
	raw, _ := json.Marshal(plugin.CapCallRequest{Capability: "checks@1", Method: "list"})
	if err := writeFrame(env.conn, request{ID: 1, Method: plugin.MethodCallCapability, Params: raw}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	env.conn.Close()
	if err := <-h.capWait; err == nil {
		t.Fatal("the provider call outlived the consumer's connection")
	}
}

func (h *fakeHost) JobStatus(id string, r plugin.JobStatusRequest) (plugin.JobStatus, error) {
	return plugin.JobStatus{ID: r.ID, State: plugin.JobOK}, nil
}
