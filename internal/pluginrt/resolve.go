package pluginrt

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Plan implements plugin.Lifecycle.
func (m *Manager) Plan(ref string) (plugin.InstallPlan, error) {
	recs, err := m.records(nil)
	if err != nil {
		return plugin.InstallPlan{}, err
	}
	v, err := m.fetchAndVerify(plugin.InstallRequest{Ref: ref})
	if err != nil {
		return plugin.InstallPlan{}, err
	}
	defer v.cleanup()
	if err := protocol.HostAPICompatible(v.pkg.Manifest.HostAPI); err != nil {
		return plugin.InstallPlan{}, err
	}
	p := &planner{m: m, recs: recs, cat: m.catalog(), minors: map[string]int{}, bindings: m.bindingsSnapshot()}
	root := v.pkg.Manifest
	if err := p.resolve(root, []string{root.ID}, 0); err != nil {
		return plugin.InstallPlan{}, err
	}
	_, installed := recs.byID[root.ID]
	p.steps = append(p.steps, stepOf(root, v.trust, "", installed, v.pkg.SHA256))
	return plugin.InstallPlan{Steps: p.steps, Notes: p.notes, Choices: p.choices}, nil
}

func stepOf(mf manifest.Manifest, trust plugin.Trust, forID string, installed bool, sha string) plugin.PlanStep {
	var details []string
	for _, l := range plugin.ConsentLines(mf, mf.Permissions) {
		for _, d := range l.Details {
			details = append(details, l.Name+": "+d)
		}
	}
	return plugin.PlanStep{ID: mf.ID, Name: mf.Name, Version: mf.Version, Trust: trust, Permissions: mf.Permissions,
		Provides: mf.Provides, For: forID, Installed: installed, SHA256: sha, Details: details,
		Placements: plugin.PlacementLabels(mf), ConsentDigest: plugin.ConsentDigest(mf, mf.Permissions, sha)}
}

type planner struct {
	m        *Manager
	recs     records
	cat      capability.Catalog
	bindings []Binding
	steps    []plugin.PlanStep
	notes    []string
	choices  []plugin.PlanChoice
	minors   map[string]int // capability key -> contract minor of a provider already in the plan
}

// resolve adds the providers mf's mandatory requirements need; chain alternates plugin ids and capability keys and ends with mf's id.
func (p *planner) resolve(mf manifest.Manifest, chain []string, depth int) error {
	for _, q := range mf.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil || q.Optional {
			continue
		}
		key := ref.Key()
		if id, ok := p.satisfiedBy(mf.ID, key, ref.Minor); ok {
			if i := slices.Index(chain, id); i >= 0 && i%2 == 0 {
				return cycleError(append(slices.Clone(chain), key, id))
			}
			continue
		}
		if id, ok := p.communityProvider(mf.ID, key, ref.Minor); ok {
			choice := plugin.PlanChoice{Consumer: mf.ID, Capability: key, Provider: id}
			note := fmt.Sprintf("choose a provider: trinetra plugin bind %s %s %s", mf.ID, key, id)
			if def, verified, ok := p.defaultProvider(key); ok && verified && def != id {
				choice.Default = def
				note += fmt.Sprintf(" (or install the verified default, %s: trinetra plugin install %s)", def, def)
			}
			p.notes = append(p.notes, note)
			p.choices = append(p.choices, choice)
			continue
		}
		if err := p.addDefault(mf.ID, key, ref.Minor, chain, depth); err != nil {
			return err
		}
	}
	return nil
}

func (p *planner) satisfiedBy(consumer, key string, floor int) (string, bool) {
	if minor, ok := p.minors[key]; ok && minor >= floor {
		return "", true
	}
	if b, ok := findBinding(p.bindings, consumer, key); ok && b.Manual {
		if prov, ok := p.recs.byID[b.Provider]; ok && prov.State == plugin.StateEnabled && p.provides(prov, key, floor) {
			return prov.ID, true
		}
	}
	for _, rec := range p.recs.list {
		if rec.ID != consumer && isVerified(rec.Trust) && rec.State == plugin.StateEnabled && p.provides(rec, key, floor) {
			return rec.ID, true
		}
	}
	for _, rec := range p.recs.list {
		if rec.ID != consumer && isVerified(rec.Trust) && rec.State != plugin.StateRevoked && rec.State != plugin.StateIncompatible &&
			p.provides(rec, key, floor) {
			p.notes = append(p.notes, fmt.Sprintf("%s is provided by %s, which is not enabled: trinetra plugin enable %s", key, rec.ID, rec.ID))
			return rec.ID, true
		}
	}
	return "", false
}

func (p *planner) defaultProvider(key string) (string, bool, bool) {
	if p.cat == nil {
		return "", false, false
	}
	return p.cat.DefaultProvider(key)
}

// communityProvider finds an installed, enabled, unverified provider of key; the admin binds it by hand, it is never auto-bound.
func (p *planner) communityProvider(consumer, key string, floor int) (string, bool) {
	for _, rec := range p.recs.list {
		if rec.ID != consumer && !isVerified(rec.Trust) && rec.State == plugin.StateEnabled && p.provides(rec, key, floor) {
			return rec.ID, true
		}
	}
	return "", false
}

func (p *planner) provides(rec plugin.Installed, key string, floor int) bool {
	c, err := p.m.contractFor(rec, key)
	return err == nil && c.Minor >= floor
}

func (p *planner) addDefault(consumer, key string, floor int, chain []string, depth int) error {
	noProvider := func() error {
		msg := key + " has no verified provider; install one first"
		if p.cat != nil {
			if known := p.cat.Providers(key); len(known) > 0 {
				msg += " (known providers: " + strings.Join(known, ", ") + ")"
			}
		}
		return fmt.Errorf("%s", msg)
	}
	if p.cat == nil {
		return noProvider()
	}
	id, verified, ok := p.cat.DefaultProvider(key)
	if !ok || !verified || !manifest.IDPattern.MatchString(id) {
		return noProvider()
	}
	if i := slices.Index(chain, id); i >= 0 && i%2 == 0 {
		return cycleError(append(slices.Clone(chain), key, id))
	}
	if depth+1 > capability.MaxResolveDepth {
		return fmt.Errorf("requirements nest deeper than %d levels: %s", capability.MaxResolveDepth, strings.Join(append(slices.Clone(chain), key, id), " → "))
	}
	v, err := p.m.fetchAndVerify(plugin.InstallRequest{Ref: id, RequireVerified: true})
	if err != nil {
		return fmt.Errorf("%s: default provider %s: %w", key, id, err)
	}
	defer v.cleanup()
	mf := v.pkg.Manifest
	c, hasContract := v.pkg.Contracts[key]
	if !isVerified(v.trust) || !slices.Contains(mf.Provides, key) || !hasContract || c.Minor < floor {
		return noProvider()
	}
	if err := protocol.HostAPICompatible(mf.HostAPI); err != nil {
		return fmt.Errorf("%s: default provider %s: %w", key, id, err)
	}
	if err := p.resolve(mf, append(slices.Clone(chain), key, id), depth+1); err != nil {
		return err
	}
	_, installed := p.recs.byID[id]
	p.steps = append(p.steps, stepOf(mf, v.trust, consumer, installed, v.pkg.SHA256))
	for k, pc := range v.pkg.Contracts {
		p.minors[k] = max(p.minors[k], pc.Minor)
	}
	return nil
}

func cycleError(path []string) error {
	return fmt.Errorf("mandatory requirement cycle: %s", strings.Join(path, " → "))
}

// dependents maps each capability to the enabled consumers that would be left without a provider once the plugins in removed are gone.
func (m *Manager) dependents(removed map[string]bool, r records) map[string][]string {
	out := map[string][]string{}
	for _, b := range m.bindingsSnapshot() {
		cons, ok := r.byID[b.Consumer]
		if !removed[b.Provider] || !ok || removed[b.Consumer] || cons.State != plugin.StateEnabled {
			continue
		}
		floor, optional, ok := requirementOf(cons.Manifest, b.Capability)
		if !ok || optional {
			continue
		}
		spare := false
		for _, id := range m.candidates(r, b.Consumer, b.Capability, floor, true) {
			spare = spare || !removed[id]
		}
		if !spare && !slices.Contains(out[b.Capability], b.Consumer) {
			out[b.Capability] = append(out[b.Capability], b.Consumer)
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

func removeGuardError(id string, deps map[string][]string) error {
	keys := make([]string, 0, len(deps))
	for k := range deps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + " to: " + strings.Join(deps[k], ", ")
	}
	return fmt.Errorf("%w: %s provides %s; uninstall them first or use --force", protocol.ErrRemoveGuard, id, strings.Join(parts, "; "))
}

func flatten(deps map[string][]string) []string {
	var out []string
	for _, cs := range deps {
		for _, c := range cs {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// RemoveForce implements plugin.Lifecycle.
func (m *Manager) RemoveForce(id, actor, via string) ([]string, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.removeLocked(id, actor, via, true)
}

// removeLocked removes id; with force it first disables the consumers that would lose their only provider.
func (m *Manager) removeLocked(id, actor, via string, force bool) ([]string, error) {
	rec, err := m.d.Store.Load(id)
	if err != nil {
		return nil, err
	}
	var disabled []string
	if len(rec.Manifest.Provides) > 0 {
		if err := m.ensureBindings(); err != nil {
			return nil, err
		}
		r, err := m.records(nil)
		if err != nil {
			return nil, err
		}
		deps := m.dependents(map[string]bool{id: true}, r)
		if len(deps) > 0 && !force {
			return nil, removeGuardError(id, deps)
		}
		disabled = flatten(deps)
	}
	var done []string
	fail := func(err error) ([]string, error) {
		m.restoreConsumers(done, id, actor, via)
		return nil, err
	}
	for _, c := range disabled {
		if err := m.disableLocked(c, actor, via, "forced by removal of "+id); err != nil {
			return fail(err)
		}
		done = append(done, c)
	}
	if err := m.disableLocked(id, actor, via, ""); err != nil {
		return fail(err)
	}
	if rec.State == plugin.StateEnabled {
		done = append([]string{id}, done...)
	}
	if err := m.d.Store.Delete(id); err != nil {
		return fail(err)
	}
	if f, ok := m.host().(SeriesForgetter); ok {
		f.Forget(id)
	}
	m.audit(actor, via, "plugin.remove", id, rec.Version, "")
	m.resolveBindingsLocked(actor, via)
	return disabled, nil
}

// restoreConsumers re-enables the plugins a failed removal had disabled, providers first, with their declared permissions.
func (m *Manager) restoreConsumers(ids []string, removed, actor, via string) {
	for _, c := range ids {
		rec, err := m.d.Store.Load(c)
		if err != nil {
			m.audit(actor, via, "plugin.failed", c, "", fmt.Sprintf("could not restore %s after failed removal of %s: %v", c, removed, err))
			continue
		}
		perms := rec.Manifest.Permissions
		err = m.enableLocked(plugin.EnableRequest{ID: c, Actor: actor, Via: via, Accepted: perms, AcknowledgedRisk: !isVerified(rec.Trust),
			ConsentDigest: plugin.ConsentDigest(rec.Manifest, perms, rec.PackageSHA256)})
		if err != nil {
			m.audit(actor, via, "plugin.failed", c, rec.Version, fmt.Sprintf("could not restore after failed removal of %s: %v", removed, err))
			continue
		}
		m.audit(actor, via, "plugin.enable", c, rec.Version, "restored after failed removal of "+removed)
	}
}

type capChanges struct{ newRequires, newProvides, removed, affected, rebind []string }

// capDelta compares the capabilities mf declares with cur's: requirements and provided capabilities it adds or tightens, provided ones it drops, the consumers bound to those, and the explicit bindings it ends.
func (m *Manager) capDelta(cur plugin.Installed, mf manifest.Manifest, trust plugin.Trust) capChanges {
	var d capChanges
	for _, q := range mf.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		oldFloor, oldOptional, had := requirementOf(cur.Manifest, ref.Key())
		if !had || ref.Minor > oldFloor || (oldOptional && !q.Optional) {
			d.newRequires = append(d.newRequires, q.Capability)
		}
	}
	for _, k := range mf.Provides {
		if !slices.Contains(cur.Manifest.Provides, k) {
			d.newProvides = append(d.newProvides, k)
		}
	}
	bs := m.bindingsSnapshot()
	for _, k := range cur.Manifest.Provides {
		if slices.Contains(mf.Provides, k) {
			continue
		}
		d.removed = append(d.removed, k)
		for _, b := range bs {
			if b.Provider == cur.ID && b.Capability == k && !slices.Contains(d.affected, b.Consumer) {
				d.affected = append(d.affected, b.Consumer)
			}
		}
	}
	sort.Strings(d.affected)
	if trust != plugin.TrustVerified {
		reads := readPerms(mf.Permissions)
		for _, b := range bs {
			if b.Provider != cur.ID || !b.Manual || !b.BoundUnofficial || b.ContractHash == "" || !slices.Contains(mf.Provides, b.Capability) {
				continue
			}
			wider := slices.ContainsFunc(reads, func(p manifest.Permission) bool { return !slices.Contains(b.ProviderReads, p) })
			if (mf.Contracts[b.Capability] != b.ContractHash || wider) && !slices.Contains(d.rebind, b.Consumer) {
				d.rebind = append(d.rebind, b.Consumer)
			}
		}
		sort.Strings(d.rebind)
	}
	return d
}
