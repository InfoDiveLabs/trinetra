package trinetra

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type hostTestInventory struct {
	mu sync.Mutex
	m  map[string]plugin.Installed
}

func newHostTestInventory(ps ...plugin.Installed) *hostTestInventory {
	inv := &hostTestInventory{m: map[string]plugin.Installed{}}
	for _, p := range ps {
		inv.m[p.ID] = p
	}
	return inv
}

func (i *hostTestInventory) Get(id string) (plugin.Installed, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	p, ok := i.m[id]
	return p, ok
}

func (i *hostTestInventory) Enabled() []plugin.Installed {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []plugin.Installed
	for _, p := range i.m {
		if p.State == plugin.StateEnabled {
			out = append(out, p)
		}
	}
	return out
}

func (i *hostTestInventory) ConfigValues(id string) (protocol.ConfigResponse, error) {
	return protocol.ConfigResponse{Revision: 1, Values: map[string]json.RawMessage{}}, nil
}

func (i *hostTestInventory) Endpoint(id string) (string, string, bool) { return "", "", false }

func enabledInstalled(id string, perms ...manifest.Permission) plugin.Installed {
	return plugin.Installed{ID: id, Version: "1.0.0", State: plugin.StateEnabled, Granted: perms,
		Manifest: manifest.Manifest{ID: id, Permissions: perms}}
}

// sdkInstalled is an enabled plugin whose manifest is the one pluginsdktest.ManifestJSON(id) embeds.
func sdkInstalled(t *testing.T, id string, perms ...manifest.Permission) plugin.Installed {
	t.Helper()
	m, err := manifest.DecodeSource(pluginsdktest.ManifestJSON(id))
	if err != nil {
		t.Fatal(err)
	}
	return plugin.Installed{ID: id, Version: m.Version, State: plugin.StateEnabled, Granted: perms, Manifest: m}
}

func TestWireHostSetsRegistryAndUI(t *testing.T) {
	var delivered []Alert
	d := &pluginDeps{
		stateDir:     t.TempDir(),
		inventory:    newHostTestInventory(enabledInstalled("probe", manifest.PermAlertsRaise)),
		deliverAlert: func(a Alert) { delivered = append(delivered, a) },
		submitSeries: func(int64, MetricSet) bool { return true },
		now:          time.Now,
	}
	wireHost(d)
	t.Cleanup(func() {
		for _, s := range d.stops {
			s()
		}
	})
	if d.hostReg == nil || d.ui == nil {
		t.Fatalf("hostReg=%v ui=%v", d.hostReg, d.ui)
	}
	if len(d.starts) != 1 || len(d.stops) != 1 {
		t.Fatalf("starts=%d stops=%d", len(d.starts), len(d.stops))
	}
	d.starts[0]()
	if d.hostReg.HostSocket() != "" {
		t.Fatal("listener started without a host dir")
	}
	if _, err := d.hostReg.Register("probe", []manifest.Permission{manifest.PermAlertsRaise}, false); err != nil {
		t.Fatal(err)
	}
	d.hostReg.(*pluginhost.Service).Registrar.MarkHello("probe", "")
	if pluginAlertBook.Load() == nil {
		t.Fatal("alert book not registered with the inproc API")
	}
	svc := d.hostReg.(*pluginhost.Service)
	if err := svc.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "k", Severity: "critical", Title: "down"}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || delivered[0].Severity != SevCritical || delivered[0].Source != "plugin:probe" ||
		delivered[0].Key != "plugin.probe.k" || delivered[0].Kind != "fire" {
		t.Fatalf("%+v", delivered)
	}
}

func TestWireHostStartsListenerOnHostDir(t *testing.T) {
	d := &pluginDeps{stateDir: t.TempDir(), hostDir: hostapiShortDir(t) + "/run", inventory: newHostTestInventory()}
	wireHost(d)
	d.starts[0]()
	if d.hostReg.HostSocket() == "" {
		t.Fatal("no host socket")
	}
	for _, s := range d.stops {
		s()
	}
	if pluginAlertBook.Load() != nil {
		t.Fatal("alert book still registered after stop")
	}
}

func TestActiveAlertsIncludesPluginAlerts(t *testing.T) {
	d := &pluginDeps{stateDir: t.TempDir(), inventory: newHostTestInventory(enabledInstalled("probe", manifest.PermAlertsRaise))}
	wireHost(d)
	t.Cleanup(func() { d.stops[0]() })
	svc := d.hostReg.(*pluginhost.Service)
	_, _ = svc.Register("probe", []manifest.Permission{manifest.PermAlertsRaise}, false)
	svc.Registrar.MarkHello("probe", "")
	if err := svc.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "check.down", Severity: "warning", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	api := &inprocAPI{stateDir: t.TempDir()}
	recs, err := api.ActiveAlerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Key != "plugin.probe.check.down" || recs[0].Source != "plugin:probe" || recs[0].Severity != "warning" {
		t.Fatalf("%+v", recs)
	}
}

func TestFileAPIActiveAlertsIncludesPluginAlerts(t *testing.T) {
	stateDir := t.TempDir()
	d := &pluginDeps{stateDir: stateDir, inventory: newHostTestInventory(enabledInstalled("probe", manifest.PermAlertsRaise))}
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	_, _ = svc.Register("probe", []manifest.Permission{manifest.PermAlertsRaise}, false)
	svc.Registrar.MarkHello("probe", "")
	if err := svc.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "check.down", Severity: "critical", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	d.stops[0]()
	state := NewAlertState()
	state.Active["cpu"] = ActiveAlert{Since: 1000, Reason: "cpu high", Critical: true}
	if err := state.Save(filepath.Join(stateDir, "alerts.json")); err != nil {
		t.Fatal(err)
	}
	recs, err := newFileAPI(stateDir, config.Default()).ActiveAlerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Key != "cpu" || recs[1].Key != "plugin.probe.check.down" || recs[1].Severity != "critical" {
		t.Fatalf("%+v", recs)
	}
}

func TestAckAlertRoutesPluginKeys(t *testing.T) {
	d := &pluginDeps{stateDir: t.TempDir(), inventory: newHostTestInventory(enabledInstalled("probe", manifest.PermAlertsRaise))}
	wireHost(d)
	t.Cleanup(func() { d.stops[0]() })
	svc := d.hostReg.(*pluginhost.Service)
	_, _ = svc.Register("probe", []manifest.Permission{manifest.PermAlertsRaise}, false)
	svc.Registrar.MarkHello("probe", "")
	_ = svc.Host.RaiseAlert("probe", protocol.AlertRequest{Key: "k", Severity: "info", Title: "T"})
	api := &inprocAPI{stateDir: t.TempDir()}
	if err := api.AckAlert("plugin.probe.k"); err != nil {
		t.Fatal(err)
	}
	recs, _ := api.ActiveAlerts()
	if len(recs) != 1 || !recs[0].Acked {
		t.Fatalf("%+v", recs)
	}
	if err := api.UnackAlert("plugin.probe.k"); err != nil {
		t.Fatal(err)
	}
	if recs, _ = api.ActiveAlerts(); recs[0].Acked {
		t.Fatal("still acked")
	}
	if err := api.AckAlert("plugin.probe.missing"); err == nil {
		t.Fatal("unknown plugin alert acked")
	}
	if err := api.AckAlert("cpu"); err == nil {
		t.Fatal("core key with no active alert acked")
	}
}

func hostapiShortDir(t testing.TB) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "th")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func actionTestInstalled() plugin.Installed {
	in := enabledInstalled("probe", manifest.PermSystemdControl)
	in.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermSystemdControl: {Verbs: []string{"restart"}, Unattended: true, Targets: []string{"nginx.service"}}}}
	return in
}

func restoreActionAudit(t *testing.T) {
	old := pluginActionAudit
	t.Cleanup(func() { pluginActionAudit = old })
}

func TestActionsFailClosedUntilAuditLogOpens(t *testing.T) {
	restoreActionAudit(t)
	pluginActionAudit = auditNotOpen
	d := &pluginDeps{stateDir: t.TempDir(), inventory: newHostTestInventory(actionTestInstalled()), now: time.Now}
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	c := pluginhost.Call{Plugin: "probe", Perm: manifest.PermSystemdControl, Verb: "restart", Target: "nginx.service", Kind: pluginhost.KindUnit}
	_, err := svc.Actions.Begin(c)
	if err == nil || !strings.Contains(err.Error(), "the plugin audit log is not open") {
		t.Fatalf("got %v", err)
	}
}

func TestActionsAuditToLogOnceRuntimeIsWired(t *testing.T) {
	restoreActionAudit(t)
	old := pluginAudit
	t.Cleanup(func() { pluginAudit = old })
	d := &pluginDeps{stateDir: t.TempDir(), libDir: t.TempDir(), log: testLog(t), now: time.Now}
	wireRuntime(d)
	d.inventory = newHostTestInventory(actionTestInstalled())
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	c := pluginhost.Call{Plugin: "probe", Perm: manifest.PermSystemdControl, Verb: "restart", Target: "nginx.service", Kind: pluginhost.KindUnit}
	r, err := svc.Actions.Begin(c)
	if err != nil {
		t.Fatal(err)
	}
	r.End(nil)
	b, err := os.ReadFile(filepath.Join(d.stateDir, "plugins", "audit.jsonl"))
	if err != nil || !strings.Contains(string(b), "systemd.control restart nginx.service: allowed") {
		t.Fatalf("%v %q", err, b)
	}
}

func TestWireHostOwnContainerReachesActions(t *testing.T) {
	calls := 0
	own := pluginhost.Own{ContainerID: "8f2c4e6a1b3d5f7092846a1c3e5b7d9f0a2c4e6b8d0f1a3c5e7b9d1f3a5c7e9b"}
	oldDetect, oldAudit := detectOwnContainer, pluginActionAudit
	detectOwnContainer = func() (pluginhost.Own, string) { calls++; return own, "own-container-detected" }
	pluginActionAudit = func(plugin.AuditEntry) error { return nil }
	t.Cleanup(func() { detectOwnContainer, pluginActionAudit = oldDetect, oldAudit })
	p := enabledInstalled("p", manifest.PermDockerControl)
	p.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"all"}},
	}}
	log, lines := errlogtest.New(t)
	d := &pluginDeps{stateDir: t.TempDir(), inventory: newHostTestInventory(p), now: time.Now, log: log}
	wireHost(d)
	t.Cleanup(func() { d.stops[0]() })
	acts := d.hostReg.(*pluginhost.Service).Actions
	begin := func(id string) error {
		c := pluginhost.Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web", ID: id, HostnamePath: "/var/lib/docker/containers/" + id + "/hostname", Kind: pluginhost.KindContainer}
		var err error
		if c.Ticket, err = acts.Mint(pluginhost.Ticket{Plugin: "p", Perm: c.Perm, Verb: c.Verb, Target: c.Target, User: "alice"}); err != nil {
			t.Fatal(err)
		}
		r, err := acts.Begin(c)
		if err == nil {
			r.End(nil)
		}
		return err
	}
	if err := begin(own.ContainerID); err == nil || !strings.Contains(err.Error(), "is Trinetra's own container") {
		t.Fatalf("own container: %v", err)
	}
	if err := begin("0000000000000000000000000000000000000000000000000000000000000000"); err != nil {
		t.Fatalf("other container: %v", err)
	}
	if calls != 1 {
		t.Fatalf("detected %d times, want once at wiring", calls)
	}
	if got := lines(); !slices.Contains(got, errlogtest.Line{Level: "INFO", Msg: "plugins: own-container-detected"}) {
		t.Fatalf("detection not logged: %q", got)
	}
}

func TestDaemonErrorJournalAdapter(t *testing.T) {
	old := daemonJournal
	t.Cleanup(func() { daemonJournal = old })
	daemonJournal = nil
	var j daemonErrorJournal
	j.Write(errlog.Record{Msg: "x"})
	if _, err := j.Groups(errlog.Query{}); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("groups without journal: %v", err)
	}
	if _, _, err := j.Get("0123456789ab"); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("get without journal: %v", err)
	}
	dir := t.TempDir()
	daemonJournal = errlog.Open(errlog.Options{Dir: dir, Host: "h"})
	defer daemonJournal.Close()
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "plugin:demo", Msg: "boom", ErrID: "0123456789ab"})
	daemonJournal.Flush(5 * time.Second)
	gs, err := j.Groups(errlog.Query{})
	if err != nil || len(gs) != 1 || gs[0].Component != "plugin:demo" {
		t.Fatalf("groups %+v %v", gs, err)
	}
	if _, ok, err := j.Get("0123456789ab"); !ok || err != nil {
		t.Fatalf("get %v %v", ok, err)
	}
}

func TestAdminViewUnaffectedByPluginRead(t *testing.T) {
	old := daemonJournal
	t.Cleanup(func() { daemonJournal = old })
	daemonJournal = errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "h"})
	defer daemonJournal.Close()
	const id = "0123456789ab"
	tails := map[string]string{"argv": "docker restart db", "stderr_tail": "TAIL-ERR", "stdout_tail": "TAIL-OUT", "exit": "1"}
	daemonJournal.Write(errlog.Record{Level: errlog.LevelError, Component: "broker:docker.control", ErrID: id, Msg: "restart failed", Fields: tails})
	daemonJournal.Flush(5 * time.Second)

	m := manifest.Manifest{ID: "issues", Version: "1.0.0", HostAPI: "^1.4", Permissions: []manifest.Permission{manifest.PermErrorsRead}}
	inv := newHostTestInventory(plugin.Installed{ID: "issues", Version: "1.0.0", State: plugin.StateEnabled, Granted: m.Permissions, Manifest: m})
	reg := pluginhost.NewRegistrar(control.NewTokens())
	if _, err := reg.Register("issues", m.Permissions, false); err != nil {
		t.Fatal(err)
	}
	h := pluginhost.NewHost(pluginhost.HostDeps{Inventory: func() plugin.Inventory { return inv }, Registrar: reg, Errors: daemonErrorJournal{}})
	if _, err := h.Hello("issues", protocol.HelloRequest{HostAPI: m.HostAPI, PluginVersion: m.Version, PluginID: m.ID}); err != nil {
		t.Fatal(err)
	}
	admin := daemonErrorsAPI(daemonJournal)
	adminHasTails := func(when string) {
		t.Helper()
		d, err := admin.Get(id)
		if err != nil || d.Latest.Fields["stderr_tail"] != "TAIL-ERR" || d.Latest.Fields["argv"] == "" || d.Recent[0].Fields["stdout_tail"] != "TAIL-OUT" {
			t.Errorf("%s: admin detail %+v %v", when, d, err)
		}
		gs, err := admin.Groups(core.ErrorQuery{})
		if err != nil || len(gs) != 1 || gs[0].Msg != "restart failed" {
			t.Errorf("%s: admin groups %+v %v", when, gs, err)
		}
	}
	pluginHasNoTails := func(when string) {
		t.Helper()
		resp, err := h.Errors("issues", protocol.ErrorsQuery{})
		if err != nil || len(resp.Groups) != 1 {
			t.Fatalf("%s: plugin groups %+v %v", when, resp, err)
		}
		d, err := h.Error("issues", protocol.ErrorRequest{ErrID: id})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal([]any{resp, d})
		if strings.Contains(string(b), "TAIL-") || strings.Contains(string(b), "argv") {
			t.Errorf("%s: plugin saw tails: %s", when, b)
		}
	}
	adminHasTails("before")
	pluginHasNoTails("after admin read")
	adminHasTails("after plugin read")
	pluginHasNoTails("again")
}

func TestDaemonErrorJournalSharesAdminCache(t *testing.T) {
	old := daemonJournal
	t.Cleanup(func() { daemonJournal = old })
	daemonJournal = errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "h"})
	defer daemonJournal.Close()
	if daemonErrorsAPI(daemonJournal) != daemonErrorsAPI(daemonJournal) {
		t.Fatal("each call builds a new errors API")
	}
	daemonJournal.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: "0123456789ab", Msg: "one"})
	daemonJournal.Flush(5 * time.Second)
	if gs, err := daemonErrorsAPI(daemonJournal).Groups(core.ErrorQuery{}); err != nil || len(gs) != 1 {
		t.Fatalf("admin %v %v", gs, err)
	}
	daemonJournal.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: "0123456789ac", Msg: "two"})
	daemonJournal.Flush(5 * time.Second)
	if gs, err := (daemonErrorJournal{}).Groups(errlog.Query{}); err != nil || len(gs) != 1 {
		t.Errorf("plugin path did not use the admin cache: %d groups %v", len(gs), err)
	}
}
