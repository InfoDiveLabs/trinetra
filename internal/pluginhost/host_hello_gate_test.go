package pluginhost

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func gatedCalls(r *hostRig) map[string]func() error {
	id := "probe"
	return map[string]func() error{
		protocol.MethodGetConfig: func() error { _, err := r.h.GetConfig(id); return err },
		protocol.MethodWatchConfig: func() error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := r.h.WatchConfig(ctx, id)
			return err
		},
		protocol.MethodReportStatus: func() error { return r.h.ReportStatus(id, protocol.StatusReport{State: "ok"}) },
		protocol.MethodLog:          func() error { return r.h.Log(id, protocol.LogEntry{Level: "info", Message: "x"}) },
		protocol.MethodPublishSeries: func() error {
			_, err := r.h.PublishSeries(id, protocol.PublishRequest{Metrics: map[string]float64{"a": 1}})
			return err
		},
		protocol.MethodRaiseAlert: func() error {
			return r.h.RaiseAlert(id, protocol.AlertRequest{Key: "k", Severity: "info", Title: "t"})
		},
		protocol.MethodResolveAlert: func() error { return r.h.ResolveAlert(id, protocol.ResolveRequest{Key: "k"}) },
		protocol.MethodSnapshot:     func() error { _, err := r.h.Snapshot(id); return err },
		protocol.MethodSeries:       func() error { _, err := r.h.Series(id, protocol.SeriesRequest{Metric: "a"}); return err },
		protocol.MethodCapSeries: func() error {
			_, err := r.h.CapSeries(id, protocol.CapSeriesRequest{Capability: "checks@1", Pattern: "check.*.up"})
			return err
		},
		protocol.MethodCallCapability: func() error {
			_, err := r.h.CallCapability(context.Background(), id, protocol.CapCallRequest{Capability: "checks@1", Method: "list", Request: []byte("{}")})
			return err
		},
		protocol.MethodPing: func() error {
			_, err := r.h.Ping(id, protocol.PingRequest{Host: "127.0.0.1"})
			return err
		},
		protocol.MethodLogFiles: func() error { _, err := r.h.LogFiles(id); return err },
		protocol.MethodProbe:    func() error { _, err := r.h.Probe(id, protocol.ProbeRequest{Name: "no.such.probe"}); return err },
		protocol.MethodReadLogFile: func() error {
			_, err := r.h.ReadLogFile(id, protocol.ReadLogFileRequest{Path: "/var/log/a.log"})
			return err
		},
		protocol.MethodJobStatus: func() error {
			_, err := r.h.JobStatus(id, protocol.JobStatusRequest{ID: "x"})
			return err
		},
		protocol.MethodContainerAction: func() error {
			_, err := r.h.ContainerAction(id, protocol.ContainerActionRequest{Name: "c", Verb: "start"})
			return err
		},
		protocol.MethodDockerPrune: func() error {
			_, err := r.h.DockerPrune(id, protocol.DockerPruneRequest{What: "dangling"})
			return err
		},
		protocol.MethodComposeUpdate: func() error {
			_, err := r.h.ComposeUpdate(id, protocol.ComposeUpdateRequest{Project: "shop"})
			return err
		},
		protocol.MethodReportError:  func() error { return r.h.ReportError(id, protocol.ErrorReport{Message: "x"}) },
		protocol.MethodErrors:       func() error { _, err := r.h.Errors(id, protocol.ErrorsQuery{}); return err },
		protocol.MethodError:        func() error { _, err := r.h.Error(id, protocol.ErrorRequest{ErrID: "x"}); return err },
		protocol.MethodActiveAlerts: func() error { _, err := r.h.ActiveAlerts(id); return err },
		protocol.MethodContainers:   func() error { _, err := r.h.Containers(id); return err },
		protocol.MethodContainerLogs: func() error {
			_, err := r.h.ContainerLogs(id, protocol.ContainerLogsRequest{Name: "c", Lines: 1})
			return err
		},
		protocol.MethodFleetNodes:   func() error { _, err := r.h.FleetNodes(id); return err },
		protocol.MethodAlertHistory: func() error { _, err := r.h.AlertHistory(id, protocol.AlertHistoryRequest{}); return err },
		protocol.MethodNotify: func() error {
			return r.h.NotifyChannels(id, protocol.NotifyRequest{Title: "t", Body: "b", Severity: "info"})
		},
	}
}

func allPerms() []manifest.Permission {
	var out []manifest.Permission
	seen := map[manifest.Permission]bool{}
	for _, ps := range protocol.MethodPermissions {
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
	for m := range protocol.MethodPermissions {
		if m == protocol.MethodHello {
			continue
		}
		f, ok := calls[m]
		if !ok {
			t.Errorf("%s: no gated call in the table", m)
			continue
		}
		err := f()
		if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "has not completed hello") {
			t.Errorf("%s before hello: %v", m, err)
		}
	}
}

func TestMethodsAllowedAfterHello(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", allPerms()...)
	p, _ := r.inv.Get("probe")
	p.Manifest.HostAPI = "^1.4"
	p.GrantedScope.LogFiles = []string{"/var/log/*.log"}
	r.inv.add(p)
	if _, err := r.h.Hello("probe", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	for m, f := range gatedCalls(r) {
		if err := f(); errors.Is(err, protocol.ErrPermissionDenied) && !(m == protocol.MethodProbe && strings.Contains(err.Error(), "unknown probe")) {
			t.Errorf("%s after hello: %v", m, err)
		}
	}
}

func TestHelloDoesNotSurviveReregister(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", manifest.PermMetricsRead)
	p, _ := r.inv.Get("probe")
	if _, err := r.h.Hello("probe", identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.Register("probe", []manifest.Permission{manifest.PermMetricsRead}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.ActiveAlerts("probe"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("hello survived a new registration: %v", err)
	}
}
