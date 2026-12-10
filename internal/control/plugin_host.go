package control

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func decodeParams(params json.RawMessage, v any) error {
	if len(params) == 0 {
		return nil
	}
	return json.Unmarshal(params, v)
}

// dispatchPluginHost serves one Plugin.* call for the plugin named by grant; ctx ends a capability call early.
func dispatchPluginHost(ctx context.Context, host plugin.Host, grant Grant, method string, params json.RawMessage) (json.RawMessage, error) {
	if host == nil {
		return nil, protocol.ErrUnavailable
	}
	id := grant.PluginID
	switch method {
	case protocol.MethodHello:
		var p protocol.HelloRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		p.Session = grant.Token
		v, err := host.Hello(id, p)
		return marshalResult(v, err)
	case protocol.MethodGetConfig:
		v, err := host.GetConfig(id)
		return marshalResult(v, err)
	case protocol.MethodReportStatus:
		var p protocol.StatusReport
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.ReportStatus(id, p))
	case protocol.MethodLog:
		var p protocol.LogEntry
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.Log(id, p))
	case protocol.MethodPublishSeries:
		var p protocol.PublishRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.PublishSeries(id, p)
		return marshalResult(v, err)
	case protocol.MethodRaiseAlert:
		var p protocol.AlertRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.RaiseAlert(id, p))
	case protocol.MethodResolveAlert:
		var p protocol.ResolveRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.ResolveAlert(id, p))
	case protocol.MethodSnapshot:
		v, err := host.Snapshot(id)
		return marshalResult(v, err)
	case protocol.MethodSeries:
		var p protocol.SeriesRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.Series(id, p)
		return marshalResult(v, err)
	case protocol.MethodActiveAlerts:
		v, err := host.ActiveAlerts(id)
		return marshalResult(v, err)
	case protocol.MethodContainers:
		v, err := host.Containers(id)
		return marshalResult(v, err)
	case protocol.MethodContainerLogs:
		var p protocol.ContainerLogsRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.ContainerLogs(id, p)
		return marshalResult(v, err)
	case protocol.MethodAlertHistory:
		var p protocol.AlertHistoryRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.AlertHistory(id, p)
		return marshalResult(v, err)
	case protocol.MethodNotify:
		var p protocol.NotifyRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.NotifyChannels(id, p))
	case protocol.MethodCapSeries:
		var p protocol.CapSeriesRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.CapSeries(id, p)
		return marshalResult(v, err)
	case protocol.MethodCallCapability:
		var p protocol.CapCallRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.CallCapability(ctx, id, p)
		return marshalResult(v, err)
	case protocol.MethodPing:
		var p protocol.PingRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.Ping(id, p)
		return marshalResult(v, err)
	case protocol.MethodLogFiles:
		v, err := host.LogFiles(id)
		return marshalResult(v, err)
	case protocol.MethodReadLogFile:
		var p protocol.ReadLogFileRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.ReadLogFile(id, p)
		return marshalResult(v, err)
	case protocol.MethodProbe:
		var p protocol.ProbeRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.Probe(id, p)
		return marshalResult(v, err)
	case protocol.MethodJobStatus:
		var p protocol.JobStatusRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.JobStatus(id, p)
		return marshalResult(v, err)
	case protocol.MethodContainerAction:
		var p protocol.ContainerActionRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.ContainerAction(id, p)
		return marshalResult(v, err)
	case protocol.MethodDockerPrune:
		var p protocol.DockerPruneRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.DockerPrune(id, p)
		return marshalResult(v, err)
	case protocol.MethodComposeUpdate:
		var p protocol.ComposeUpdateRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.ComposeUpdate(id, p)
		return marshalResult(v, err)
	case protocol.MethodReportError:
		var p protocol.ErrorReport
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return emptyOrErr(host.ReportError(id, p))
	case protocol.MethodErrors:
		var p protocol.ErrorsQuery
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.Errors(id, p)
		return marshalResult(v, err)
	case protocol.MethodError:
		var p protocol.ErrorRequest
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		v, err := host.Error(id, p)
		return marshalResult(v, err)
	case protocol.MethodFleetNodes:
		v, err := host.FleetNodes(id)
		return marshalResult(v, err)
	}
	return nil, fmt.Errorf("control: unknown method %q", method)
}

func marshalResult(v any, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func emptyOrErr(err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return emptyResult, nil
}

// hangupContext returns a context that ends when the peer closes conn; it consumes the connection's further input, so the caller must not read from r again.
func hangupContext(conn net.Conn, r *bufio.Reader) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	_ = conn.SetReadDeadline(time.Time{})
	safego.Once("control:plugin", func(context.Context) {
		for {
			if _, err := r.ReadByte(); err != nil {
				cancel()
				return
			}
		}
	})
	return ctx, cancel
}

// streamWatchConfig switches conn into config streaming for Plugin.WatchConfig.
func streamWatchConfig(host plugin.Host, id string, conn net.Conn, r *bufio.Reader, reqID int) {
	if host == nil {
		_ = writeFrame(conn, response{ID: reqID, Error: protocol.ErrUnavailable.Error()})
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	safego.Once("control:plugin", func(context.Context) {
		for {
			if _, err := r.ReadByte(); err != nil {
				cancel()
				return
			}
		}
	})

	ch, err := host.WatchConfig(ctx, id)
	if err != nil {
		_ = writeFrame(conn, response{ID: reqID, Error: err.Error()})
		return
	}
	if err := writeFrame(conn, response{ID: reqID, OK: true}); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case cfg, ok := <-ch:
			if !ok {
				return
			}
			result, err := json.Marshal(cfg)
			if err != nil {
				return
			}
			if err := conn.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil {
				return
			}
			if err := protocol.WriteFrame(conn, response{ID: protocol.StreamID, OK: true, Result: result}); err != nil {
				return
			}
		}
	}
}
