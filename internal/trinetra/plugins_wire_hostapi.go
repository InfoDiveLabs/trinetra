package trinetra

import (
	"errors"
	"sync/atomic"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

// pluginAlertBook is the live plugin alert store consulted by the inproc core API.
var pluginAlertBook atomic.Pointer[pluginhost.AlertBook]

func alertFromPlugin(a pluginhost.AlertOut) Alert {
	sev, err := ParseSeverity(a.Severity)
	if err != nil {
		sev = SevWarning
	}
	return Alert{Key: a.Key, Title: a.Title, Body: a.Body, Severity: sev, Kind: a.Kind, Source: a.Source, Time: a.Time}
}

// pluginActionAudit refuses every write until wireRuntime opens the audit log, so an unaudited action never runs.
var pluginActionAudit = auditNotOpen

func auditNotOpen(plugin.AuditEntry) error { return errors.New("the plugin audit log is not open") }

func wireHost(d *pluginDeps) {
	logf := d.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	nodeID := core.SelfNodeID
	var fleetFn func() core.FleetAPI
	var nodeAPI func(string) (core.API, error)
	if d.fleet != nil {
		if d.fleet.nodeID != "" {
			nodeID = d.fleet.nodeID
		}
		fleetFn = d.fleet.Fleet
		nodeAPI = d.fleet.Node
	}
	var submit func(int64, map[string]float64) bool
	if d.submitSeries != nil {
		submit = func(ts int64, ms map[string]float64) bool { return d.submitSeries(ts, MetricSet(ms)) }
	}
	svc, err := pluginhost.NewService(pluginhost.ServiceDeps{
		StateDir:    d.stateDir,
		Inventory:   func() plugin.Inventory { return d.inventory },
		Core:        d.self,
		Caps:        lazyCaps{d},
		Catalog:     func() capability.Catalog { return catalogOf(d.registry) },
		Fleet:       fleetFn,
		NodeAPI:     nodeAPI,
		NodeID:      nodeID,
		NodeName: func() string {
			if d.getCfg == nil || d.getCfg() == nil {
				return ""
			}
			return d.getCfg().ServerName()
		},
		CoreVersion: d.coreVersion,
		Submit:      submit,
		Deliver: func(a pluginhost.AlertOut) {
			if d.deliverAlert != nil {
				d.deliverAlert(alertFromPlugin(a))
			}
		},
		Report: func(a pluginhost.AlertOut) {
			if d.deliverReport != nil {
				d.deliverReport(alertFromPlugin(a))
			}
		},
		Logf: logf,
		Now:  d.now,

		LogRoots: func() []string { return pluginHostPolicy(d).LogRoots },
		ControlDeny: func() []string {
			if d.getCfg == nil || d.getCfg() == nil {
				return nil
			}
			return d.getCfg().PluginsControlDeny()
		},
		Audit: func(e plugin.AuditEntry) error { return pluginActionAudit(e) },
	})
	if err != nil {
		logf("plugins: host API unavailable: %v", err)
		return
	}
	d.hostReg = svc
	var deliverer pluginDeliverer = svc.Caller
	pluginDelivery.Store(&deliverer)
	d.ui = svc.UI
	pluginAlertBook.Store(svc.Alerts)
	d.starts = append(d.starts, func() {
		if d.hostDir == "" {
			return
		}
		if pluginIsRoot() && currentIsolation(d).Tier != pluginrt.TierSystemd {
			if err := pluginEnsureUser(); err != nil {
				logf("plugins: %v", err)
			}
		}
		if err := svc.Listen(d.hostDir); err != nil {
			logf("plugins: host socket: %v", err)
		}
	})
	d.stops = append(d.stops, func() {
		_ = svc.Close()
		pluginAlertBook.CompareAndSwap(svc.Alerts, nil)
		pluginDelivery.CompareAndSwap(&deliverer, nil)
	})
}

// lazyCaps resolves through the Manager, which is wired after the host.
type lazyCaps struct{ d *pluginDeps }

func (l lazyCaps) Resolve(consumer, ref string) (capability.Bound, error) {
	if l.d.caps == nil {
		return capability.Bound{}, plugin.ErrUnavailable
	}
	return l.d.caps.Resolve(consumer, ref)
}
