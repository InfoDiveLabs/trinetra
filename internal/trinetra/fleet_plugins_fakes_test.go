package trinetra

import (
	"fmt"
	"sync"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fleetFakeLifecycle struct {
	mu           sync.Mutex
	installs     []plugin.InstallRequest
	enables      []plugin.EnableRequest
	disables     []string
	removes      []string
	configs      []plugin.SetConfigRequest
	installed    map[string]plugin.Status
	pkgs         map[string]plugin.PackageInfo
	current      map[string]plugin.RedactedConfig
	installErr   error
	installErrFn func(plugin.InstallRequest) error
	enabled      bool
	vias         []string
}

func newFleetFakeLifecycle() *fleetFakeLifecycle {
	return &fleetFakeLifecycle{installed: map[string]plugin.Status{}, pkgs: map[string]plugin.PackageInfo{}, enabled: true}
}

func (f *fleetFakeLifecycle) List() ([]plugin.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []plugin.Status
	for _, s := range f.installed {
		out = append(out, s)
	}
	return out, nil
}

func (f *fleetFakeLifecycle) Get(id string) (plugin.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.installed[id]; ok {
		return s, nil
	}
	return plugin.Status{}, protocol.ErrNotFound
}

func (f *fleetFakeLifecycle) Install(r plugin.InstallRequest) (plugin.InstallResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installs = append(f.installs, r)
	f.vias = append(f.vias, r.Via)
	if f.installErrFn != nil {
		if err := f.installErrFn(r); err != nil {
			return plugin.InstallResult{}, err
		}
	}
	if f.installErr != nil {
		return plugin.InstallResult{}, f.installErr
	}
	return plugin.InstallResult{ID: "x", Version: "1.0.0", Enabled: f.enabled}, nil
}

func (f *fleetFakeLifecycle) Enable(r plugin.EnableRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enables = append(f.enables, r)
	return nil
}

func (f *fleetFakeLifecycle) SetTargets(plugin.SetTargetsRequest) error { return nil }

func (f *fleetFakeLifecycle) Bind(plugin.BindRequest) error { return nil }

func (f *fleetFakeLifecycle) Plan(string) (plugin.InstallPlan, error) {
	return plugin.InstallPlan{}, nil
}
func (f *fleetFakeLifecycle) RemoveForce(string, string, string) ([]string, error) {
	return nil, nil
}

func (f *fleetFakeLifecycle) Disable(id, actor, via string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disables = append(f.disables, id)
	f.vias = append(f.vias, via)
	return nil
}

func (f *fleetFakeLifecycle) Remove(id, actor, via string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, fmt.Sprintf("%s/%s/%s", id, actor, via))
	return nil
}

func (f *fleetFakeLifecycle) Update(plugin.UpdateRequest) ([]plugin.UpdateResult, error) {
	return nil, nil
}

func (f *fleetFakeLifecycle) SetConfig(r plugin.SetConfigRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs = append(f.configs, r)
	f.vias = append(f.vias, r.Via)
	return nil
}

func (f *fleetFakeLifecycle) Config(id string) (plugin.RedactedConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.installed[id]; !ok {
		return plugin.RedactedConfig{}, protocol.ErrNotFound
	}
	return f.current[id], nil
}

func (f *fleetFakeLifecycle) File(string, string) (manifest.FileDecl, []byte, error) {
	return manifest.FileDecl{}, nil, protocol.ErrNotFound
}

func (f *fleetFakeLifecycle) PackageFile(id string) (plugin.PackageInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.pkgs[id]; ok {
		return p, nil
	}
	return plugin.PackageInfo{}, protocol.ErrNotFound
}

func (f *fleetFakeLifecycle) DevAttach(plugin.DevRequest) (plugin.DevSession, error) {
	return plugin.DevSession{}, protocol.ErrUnavailable
}

func (f *fleetFakeLifecycle) DevDetach(string) error { return nil }

type fleetFakeUI struct {
	mu         sync.Mutex
	slots      []plugin.SlotOffer
	render     protocol.RenderResult
	action     protocol.ActionResult
	err        error
	gotRend    []plugin.UIRequest
	gotAct     []protocol.UIActionRequest
	refusal    plugin.ActionRefusalResult
	gotRefusal []plugin.ActionRefusalRequest
	hooks      plugin.RowHooksResult
	gotHooks   []plugin.RowHooksRequest
	tiles      []plugin.StatTile
	hooksFn    func(plugin.RowHooksRequest) (plugin.RowHooksResult, error)
	gotStats   []manifest.Role
	gotSlot    []manifest.Slot
}

func (u *fleetFakeUI) Slots(s manifest.Slot) ([]plugin.SlotOffer, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotSlot = append(u.gotSlot, s)
	return u.slots, u.err
}

func (u *fleetFakeUI) RenderSlot(r plugin.UIRequest) (protocol.RenderResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotRend = append(u.gotRend, r)
	return u.render, u.err
}

func (u *fleetFakeUI) ActionRefusal(r plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotRefusal = append(u.gotRefusal, r)
	return u.refusal, u.err
}

func (u *fleetFakeUI) RowHooks(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotHooks = append(u.gotHooks, r)
	if u.hooksFn != nil {
		return u.hooksFn(r)
	}
	return u.hooks, u.err
}

func (u *fleetFakeUI) StatTiles(role manifest.Role) ([]plugin.StatTile, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotStats = append(u.gotStats, role)
	return u.tiles, u.err
}

func (u *fleetFakeUI) InvokeAction(r protocol.UIActionRequest) (protocol.ActionResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gotAct = append(u.gotAct, r)
	return u.action, u.err
}
