package pluginhost

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	pluginGroup  = "trinetra-plugin"
	hostSockName = "host.sock"
)

// ServiceDeps are the daemon facilities a Service is built from.
type ServiceDeps struct {
	StateDir    string
	Inventory   func() plugin.Inventory
	Core        core.API
	Caps        capability.Resolver
	Catalog     func() capability.Catalog
	Fleet       func() core.FleetAPI
	NodeAPI     func(id string) (core.API, error)
	NodeID      string
	NodeName    func() string
	CoreVersion string
	Isolation   func() string
	Submit      func(ts int64, ms map[string]float64) bool
	Deliver     func(AlertOut)
	Report      func(AlertOut)
	Log         errlog.Logger
	Errors      ErrorJournal
	Now         func() time.Time
	LogRoots    func() []string
	ControlDeny func() []string
	Audit       func(plugin.AuditEntry) error
	// Own names the container Trinetra runs in; nil means it runs in one it cannot identify.
	Own func() Own

	ProbeRun     func(ctx context.Context, argv []string, max int) ([]byte, int, error)
	ProbeRead    func(ctx context.Context, path string, max int) ([]byte, error)
	DockerPrefix func() []string

	ContainerDetails func(ctx context.Context) ([]ContainerDetail, error)
	ContainerResolve func(ctx context.Context, name string) (ContainerFacts, string, bool, error)
	ContainerExec    func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error)
	ContainerVerify  func(ctx context.Context, id, name string) error
	DockerPrune      func(ctx context.Context, what string, out io.Writer) error
	ComposeProject   func(ctx context.Context, name string) (ComposeProject, error)
	ComposeCheck     func(p ComposeProject) error
	ComposeRun       func(ctx context.Context, p ComposeProject, step string, out io.Writer) error
}

// Service bundles the host pieces and implements plugin.HostRegistry.
type Service struct {
	Host      *Host
	UI        *UI
	Caller    *Caller
	Registrar *Registrar
	Alerts    *AlertBook
	Series    *SeriesGate
	Logs      *LogSink
	Actions   *Actions
	Jobs      *Jobs
	// BrokerErrors is the broker error report; nil without a state dir.
	BrokerErrors *BrokerErrors

	notice func(id string, n protocol.EventNotice)
	now    func() time.Time
	tokens *control.Tokens
	core   core.API
	mu     sync.Mutex
	ln     net.Listener
	sock   string
}

var _ plugin.HostRegistry = (*Service)(nil)

// NewService builds the host pieces; the alert book is loaded from StateDir/plugins/alerts.json.
func NewService(d ServiceDeps) (*Service, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	book, err := OpenAlertBook(filepath.Join(d.StateDir, "plugins", "alerts.json"), d.Deliver, d.Now)
	if err != nil {
		return nil, err
	}
	tokens := control.NewTokens()
	reg := NewRegistrar(tokens)
	series := NewSeriesGate(d.StateDir, d.Submit, d.Now)
	logs := NewLogSink(d.Log, d.Now)
	caller := NewCaller(d.Inventory)
	caller.helloed = reg.Helloed
	var reports *Reports
	if d.Report != nil {
		reports = NewReports(d.Report, d.Now)
	}
	own := d.Own
	if own == nil {
		own = func() Own { return Own{Unknown: true} }
	}
	svc := &Service{}
	actions := NewActions(ActionDeps{
		Scope: func(id string) (manifest.Scope, bool) {
			if d.Inventory == nil {
				return manifest.Scope{}, false
			}
			inv := d.Inventory()
			if inv == nil {
				return manifest.Scope{}, false
			}
			p, ok := inv.Get(id)
			return p.GrantedScope, ok
		},
		Deny:  d.ControlDeny,
		Own:   own,
		Audit: d.Audit,
		Emit:  svc.Broadcast,
		Now:   d.Now,
	})
	var brokerErrs *BrokerErrors
	if d.StateDir != "" {
		brokerErrs = NewBrokerErrors(BrokerErrorsPath(d.StateDir), d.Log.Errorf, d.Now)
	}
	jobs := NewJobs(d.Now, func(id, kind string, payload any) { svc.notifyOne(id, kind, payload) })
	host := NewHost(HostDeps{
		Actions: actions, Jobs: jobs,
		Inventory: d.Inventory, Registrar: reg, Series: series, Alerts: book, Logs: logs, Reports: reports, Core: d.Core, Caps: d.Caps,
		Serve: caller.Serve, Catalog: d.Catalog,
		Fleet: d.Fleet, NodeAPI: d.NodeAPI, NodeID: d.NodeID, CoreVersion: d.CoreVersion, Isolation: d.Isolation, Now: d.Now,
		LogRoots: d.LogRoots,
		ProbeRun: d.ProbeRun, ProbeRead: d.ProbeRead, DockerPrefix: d.DockerPrefix,
		ContainerDetails: d.ContainerDetails, Log: d.Log,
		ContainerResolve: d.ContainerResolve, ContainerExec: d.ContainerExec, DockerPrune: d.DockerPrune,
		ContainerVerify: d.ContainerVerify, BrokerErrors: brokerErrs, Errors: d.Errors,
		ComposeProject: d.ComposeProject, ComposeCheck: d.ComposeCheck, ComposeRun: d.ComposeRun,
	})
	*svc = Service{Host: host, UI: NewUI(d.Inventory, caller, reg, actions, d.NodeName), Caller: caller, Registrar: reg, Alerts: book,
		Series: series, Logs: logs, Actions: actions, Jobs: jobs, BrokerErrors: brokerErrs, notice: caller.Event, now: d.Now, tokens: tokens, core: d.Core}
	return svc, nil
}

// Listen creates hostDir (0750) and serves hostDir/host.sock (0660), group-owned by trinetra-plugin when that group exists.
func (s *Service) Listen(hostDir string) error {
	if err := os.MkdirAll(hostDir, 0o750); err != nil {
		return err
	}
	if err := os.Chmod(hostDir, 0o750); err != nil {
		return err
	}
	gid := pluginGID()
	if gid >= 0 {
		_ = os.Chown(hostDir, -1, gid)
	}
	sock := filepath.Join(hostDir, hostSockName)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		ln.Close()
		return err
	}
	if gid >= 0 {
		_ = os.Chown(sock, -1, gid)
	}
	s.mu.Lock()
	s.ln, s.sock = ln, sock
	s.mu.Unlock()
	safego.Go("plugins:host", func(context.Context) { _ = control.ServeAuth(s.core, s.Host, ln, s.tokens) })
	return nil
}

func pluginGID() int {
	g, err := user.LookupGroup(pluginGroup)
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(g.Gid)
	if err != nil {
		return -1
	}
	return n
}

// Close stops the listener and removes the socket.
func (s *Service) Close() error {
	if s.Jobs != nil {
		s.Jobs.StopAll()
	}
	s.BrokerErrors.Close()
	s.mu.Lock()
	ln, sock := s.ln, s.sock
	s.ln = nil
	s.mu.Unlock()
	if ln == nil {
		return nil
	}
	err := ln.Close()
	_ = os.Remove(sock)
	return err
}

// Register admits id to the host socket and returns its token.
func (s *Service) Register(id string, granted []manifest.Permission, dev bool) (string, error) {
	return s.Registrar.Register(id, granted, dev)
}

// ResetHello forgets id's completed hello and closes its config streams.
func (s *Service) ResetHello(id string) { s.Host.ResetHello(id) }

// HelloRefusal returns the last refusal of id's hello, or nil.
func (s *Service) HelloRefusal(id string) error { return s.Host.HelloRefusal(id) }

// Unregister revokes id's token and ends its streams and queued events.
func (s *Service) Unregister(id string) {
	s.Registrar.Unregister(id)
	if s.Actions != nil {
		s.Actions.DropTickets(id)
	}
	s.Host.Disconnect(id)
	s.Host.clearRefusal(id)
	s.Caller.Stop(id)
}

// NotifyConfig pushes cfg to id's config streams and tells it a change happened.
func (s *Service) NotifyConfig(id string, cfg protocol.ConfigResponse) {
	s.Host.Notify(id, cfg)
	s.Caller.Event(id, protocol.EventNotice{Kind: protocol.EventConfigChanged, Time: time.Now().Unix()})
}

// ValidateConfig asks the running plugin to validate values.
func (s *Service) ValidateConfig(id string, values map[string]json.RawMessage) (manifest.FieldErrors, error) {
	return s.Caller.ValidateConfig(context.Background(), id, values)
}

// Health summarizes id's host-side observations.
func (s *Service) Health(id string) plugin.Health {
	st, at := s.Logs.Status(id)
	serveErrs, serveRej := s.Host.ServeStats(id)
	return plugin.Health{
		Status: st, ReportedAt: at, Connected: s.Host.Connected(id), SeriesCount: s.Series.Count(id),
		SeriesRejected: s.Series.Rejected(id), LogsDropped: s.Logs.Dropped(id), EventsDropped: s.Caller.EventsDropped(id),
		ServeErrors: serveErrs, ServeRejected: serveRej,
		RecentLogs: s.Logs.Recent(id),
	}
}

// Forget drops the state held for id; the runtime calls it when a plugin is removed.
func (s *Service) Forget(id string) {
	s.Series.Forget(id)
	if s.Logs != nil {
		s.Logs.Forget(id)
	}
	s.Host.Forget(id)
}

// ResolveAll resolves every active alert of id.
func (s *Service) ResolveAll(id, reason string) { s.Alerts.ResolveAll(id, reason) }

// HostSocket returns the listening socket path, or "" before Listen.
func (s *Service) HostSocket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sock
}

// Broadcast sends an EventNotice to every helloed plugin granted perm; an empty perm reaches none.
func (s *Service) Broadcast(kind string, perm manifest.Permission, payload any) {
	if perm == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	n := protocol.EventNotice{Kind: kind, Time: s.now().Unix(), Payload: raw}
	for _, id := range s.Registrar.Holders(perm) {
		s.notice(id, n)
	}
}

func (s *Service) notifyOne(id, kind string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.notice(id, protocol.EventNotice{Kind: kind, Time: s.now().Unix(), Payload: raw})
}
