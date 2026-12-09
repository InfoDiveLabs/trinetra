package pluginhost

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func gatedCalls(r *hostRig) map[string]func() error {
	id := "probe"
	return map[string]func() error{
		plugin.MethodGetConfig: func() error { _, err := r.h.GetConfig(id); return err },
		plugin.MethodWatchConfig: func() error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := r.h.WatchConfig(ctx, id)
			return err
		},
		plugin.MethodReportStatus: func() error { return r.h.ReportStatus(id, plugin.StatusReport{State: "ok"}) },
		plugin.MethodLog:          func() error { return r.h.Log(id, plugin.LogEntry{Level: "info", Message: "x"}) },
		plugin.MethodPublishSeries: func() error {
			_, err := r.h.PublishSeries(id, plugin.PublishRequest{Metrics: map[string]float64{"a": 1}})
			return err
		},
		plugin.MethodRaiseAlert: func() error {
			return r.h.RaiseAlert(id, plugin.AlertRequest{Key: "k", Severity: "info", Title: "t"})
		},
		plugin.MethodResolveAlert: func() error { return r.h.ResolveAlert(id, plugin.ResolveRequest{Key: "k"}) },
		plugin.MethodSnapshot:     func() error { _, err := r.h.Snapshot(id); return err },
		plugin.MethodSeries:       func() error { _, err := r.h.Series(id, plugin.SeriesRequest{Metric: "a"}); return err },
		plugin.MethodCapSeries: func() error {
			_, err := r.h.CapSeries(id, plugin.CapSeriesRequest{Capability: "checks@1", Pattern: "check.*.up"})
			return err
		},
		plugin.MethodCallCapability: func() error {
			_, err := r.h.CallCapability(context.Background(), id, plugin.CapCallRequest{Capability: "checks@1", Method: "list", Request: []byte("{}")})
			return err
		},
		plugin.MethodPing: func() error {
			_, err := r.h.Ping(id, plugin.PingRequest{Host: "127.0.0.1"})
			return err
		},
		plugin.MethodLogFiles: func() error { _, err := r.h.LogFiles(id); return err },
		plugin.MethodProbe:    func() error { _, err := r.h.Probe(id, plugin.ProbeRequest{Name: "no.such.probe"}); return err },
		plugin.MethodReadLogFile: func() error {
			_, err := r.h.ReadLogFile(id, plugin.ReadLogFileRequest{Path: "/var/log/a.log"})
			return err
		},
		plugin.MethodJobStatus: func() error {
			_, err := r.h.JobStatus(id, plugin.JobStatusRequest{ID: "x"})
			return err
		},
		plugin.MethodActiveAlerts: func() error { _, err := r.h.ActiveAlerts(id); return err },
		plugin.MethodContainers:   func() error { _, err := r.h.Containers(id); return err },
		plugin.MethodContainerLogs: func() error {
			_, err := r.h.ContainerLogs(id, plugin.ContainerLogsRequest{Name: "c", Lines: 1})
			return err
		},
		plugin.MethodFleetNodes:   func() error { _, err := r.h.FleetNodes(id); return err },
		plugin.MethodAlertHistory: func() error { _, err := r.h.AlertHistory(id, plugin.AlertHistoryRequest{}); return err },
		plugin.MethodNotify: func() error {
			return r.h.NotifyChannels(id, plugin.NotifyRequest{Title: "t", Body: "b", Severity: "info"})
		},
	}
}

func allPerms() []plugin.Permission {
	var out []plugin.Permission
	seen := map[plugin.Permission]bool{}
	for _, ps := range plugin.MethodPermissions {
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func TestMethodsRefusedBeforeHello(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", allPerms()...)
	calls := gatedCalls(r)
	for m := range plugin.MethodPermissions {
		if m == plugin.MethodHello {
			continue
		}
		f, ok := calls[m]
		if !ok {
			t.Errorf("%s: no gated call in the table", m)
			continue
		}
		err := f()
		if !errors.Is(err, plugin.ErrPermissionDenied) || !strings.Contains(err.Error(), "has not completed hello") {
			t.Errorf("%s before hello: %v", m, err)
		}
	}
}

func TestMethodsAllowedAfterHello(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", allPerms()...)
	p, _ := r.inv.Get("probe")
	p.Manifest.HostAPI = "^1.3"
	p.GrantedScope.LogFiles = []string{"/var/log/*.log"}
	r.inv.add(p)
	if _, err := r.h.Hello("probe", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	for m, f := range gatedCalls(r) {
		if err := f(); errors.Is(err, plugin.ErrPermissionDenied) && !(m == plugin.MethodProbe && strings.Contains(err.Error(), "unknown probe")) {
			t.Errorf("%s after hello: %v", m, err)
		}
	}
}

func TestHelloDoesNotSurviveReregister(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", plugin.PermMetricsRead)
	p, _ := r.inv.Get("probe")
	if _, err := r.h.Hello("probe", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.Register("probe", []plugin.Permission{plugin.PermMetricsRead}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.ActiveAlerts("probe"); !errors.Is(err, plugin.ErrPermissionDenied) {
		t.Fatalf("hello survived a new registration: %v", err)
	}
}
