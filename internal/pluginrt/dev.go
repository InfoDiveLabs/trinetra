package pluginrt

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func goos() string   { return runtime.GOOS }
func goarch() string { return runtime.GOARCH }

type devSession struct {
	rec       plugin.Installed
	token     string
	socket    string
	contracts map[string]capability.Contract
}

func (m *Manager) devSession(id string) (devSession, bool) {
	m.rmu.RLock()
	defer m.rmu.RUnlock()
	s, ok := m.dev[id]
	return s, ok
}

// DevAttach implements plugin.Lifecycle.
func (m *Manager) DevAttach(req plugin.DevRequest) (plugin.DevSession, error) {
	if !m.d.AllowUnverified() {
		return plugin.DevSession{}, protocol.ErrUnverifiedDisallowed
	}
	h := m.host()
	if h == nil {
		return plugin.DevSession{}, protocol.ErrUnavailable
	}
	b, err := os.ReadFile(filepath.Join(req.Dir, "plugin.json"))
	if err != nil {
		return plugin.DevSession{}, err
	}
	mf, err := manifest.Decode(b)
	if err != nil {
		return plugin.DevSession{}, err
	}
	if err := manifest.CapsMinAPIError(mf); err != nil {
		return plugin.DevSession{}, fmt.Errorf("%w: %v", protocol.ErrIncompatible, err)
	}
	contracts, _, err := capability.ReadDir(filepath.Join(req.Dir, "contracts"))
	if err != nil {
		return plugin.DevSession{}, err
	}
	if err := capability.CheckProvided(mf, contracts); err != nil {
		return plugin.DevSession{}, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if _, err := m.d.Store.Load(mf.ID); err == nil {
		return plugin.DevSession{}, fmt.Errorf("plugin %s is installed; remove it before attaching a dev build", mf.ID)
	}
	if _, ok := m.devSession(mf.ID); ok {
		return plugin.DevSession{}, fmt.Errorf("plugin %s already has a dev session", mf.ID)
	}
	for _, p := range req.Accepted {
		if !slices.Contains(mf.Permissions, p) {
			return plugin.DevSession{}, fmt.Errorf("permission %s is not declared by %s", p, mf.ID)
		}
	}
	if err := manifest.CheckTargets(req.Accepted, req.Targets); err != nil {
		return plugin.DevSession{}, err
	}
	scope := grantedScope(req.Accepted, mf).WithTargets(req.Targets)
	tok, err := h.Register(mf.ID, req.Accepted, true)
	if err != nil {
		return plugin.DevSession{}, err
	}
	sock := filepath.Join(os.TempDir(), "trinetra-plugin-dev-"+mf.ID+".sock")
	now := m.now()
	rec := plugin.Installed{ID: mf.ID, Version: mf.Version, Trust: plugin.TrustDev, Manifest: mf, State: plugin.StateEnabled,
		Granted: req.Accepted, GrantedScope: scope, GrantedPlacements: manifest.EffectivePlacements(mf), Source: "dev:" + req.Dir, InstalledAt: now, UpdatedAt: now}
	m.rmu.Lock()
	m.dev[mf.ID] = devSession{rec: rec, token: tok, socket: sock, contracts: contracts}
	m.rmu.Unlock()
	m.audit(req.Actor, "cli", "plugin.install", mf.ID, mf.Version, "dev "+req.Dir)
	m.resolveBindingsLocked(req.Actor, "cli")
	return plugin.DevSession{ID: mf.ID, Token: tok, HostSocket: h.HostSocket(), PluginSocket: sock}, nil
}

// DevDetach implements plugin.Lifecycle.
func (m *Manager) DevDetach(id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if _, ok := m.devSession(id); !ok {
		return protocol.ErrNotFound
	}
	if h := m.host(); h != nil {
		h.Unregister(id)
	}
	m.rmu.Lock()
	delete(m.dev, id)
	m.rmu.Unlock()
	m.resolveBindingsLocked("system", "cli")
	return nil
}

// Inventory returns the runtime's read view of installed plugins.
func (m *Manager) Inventory() plugin.Inventory { return inventory{m} }

type inventory struct{ m *Manager }

func (i inventory) Get(id string) (plugin.Installed, bool) { return i.m.installed(id) }
func (i inventory) Enabled() []plugin.Installed            { return i.m.Enabled() }
func (i inventory) ConfigValues(id string) (protocol.ConfigResponse, error) {
	return i.m.ConfigValues(id)
}

func (i inventory) Endpoint(id string) (socket, token string, ok bool) {
	if s, dev := i.m.devSession(id); dev {
		return s.socket, s.token, true
	}
	tok, have := i.m.token(id)
	if !have {
		return "", "", false
	}
	if running, _ := i.m.running(id); !running {
		return "", "", false
	}
	return PluginSocketPath(id), tok, true
}
