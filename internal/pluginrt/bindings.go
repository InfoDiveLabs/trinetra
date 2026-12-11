package pluginrt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const bindingsFileName = "bindings.json"

var errBindingsCorrupt = errors.New("plugins: corrupt bindings file")

// Binding records which provider satisfies a consumer's requirement; Capability is the name@major key.
type Binding struct {
	Consumer   string `json:"consumer"`
	Capability string `json:"capability"`
	Provider   string `json:"provider"`
	Manual     bool   `json:"manual,omitempty"`
	// BoundUnofficial records that the provider was not official when an admin bound it; only then does the binding stand in for the provider's read permissions.
	BoundUnofficial bool `json:"bound_unofficial,omitempty"`
	// ContractHash and ProviderReads pin what the admin bound: the binding stays explicit only while they still hold.
	ContractHash  string                `json:"contract_hash,omitempty"`
	ProviderReads []manifest.Permission `json:"provider_reads,omitempty"`
	At            int64                 `json:"at"`
}

func (b Binding) equal(o Binding) bool {
	return b.Consumer == o.Consumer && b.Capability == o.Capability && b.Provider == o.Provider && b.Manual == o.Manual &&
		b.BoundUnofficial == o.BoundUnofficial && b.ContractHash == o.ContractHash && b.At == o.At && slices.Equal(b.ProviderReads, o.ProviderReads)
}

func readPerms(granted []manifest.Permission) []manifest.Permission {
	var out []manifest.Permission
	for _, p := range granted {
		if slices.Contains(capability.ReadPermissions, p) {
			out = append(out, p)
		}
	}
	return out
}

// explicitFor reports whether b is an admin's bind of an unofficial provider that still has the contract and reads it had then.
func (b Binding) explicitFor(prov plugin.Installed, c capability.Contract) bool {
	if !b.Manual || !b.BoundUnofficial || b.ContractHash == "" || b.ContractHash != c.Hash() {
		return false
	}
	for _, p := range readPerms(prov.Granted) {
		if !slices.Contains(b.ProviderReads, p) {
			return false
		}
	}
	return true
}

type bindingsFile struct {
	Bindings []Binding `json:"bindings"`
}

// LoadBindings reads <stateDir>/plugins/bindings.json, dropping malformed entries; a missing file is empty.
func (s *Store) LoadBindings() ([]Binding, error) {
	path := filepath.Join(s.root(), bindingsFileName)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f bindingsFile
	if err := json.Unmarshal(b, &f); err != nil {
		moved := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
		if rerr := os.Rename(path, moved); rerr != nil {
			return nil, fmt.Errorf("plugins: corrupt %s and cannot move it aside: %w", bindingsFileName, rerr)
		}
		return nil, fmt.Errorf("%w: moved to %s: %v", errBindingsCorrupt, moved, err)
	}
	var out []Binding
	for _, bd := range f.Bindings {
		if _, err := manifest.ParseCapKey(bd.Capability); err != nil ||
			!manifest.IDPattern.MatchString(bd.Consumer) || !manifest.IDPattern.MatchString(bd.Provider) {
			continue
		}
		out = append(out, bd)
	}
	sortBindings(out)
	return out, nil
}

// SaveBindings writes the bindings atomically (0600).
func (s *Store) SaveBindings(bs []Binding) error {
	if bs == nil {
		bs = []Binding{}
	}
	b, err := json.MarshalIndent(bindingsFile{Bindings: bs}, "", "  ")
	if err != nil {
		return err
	}
	return update.WriteFileAtomic(filepath.Join(s.root(), bindingsFileName), b, 0o600)
}

func sortBindings(bs []Binding) {
	sort.Slice(bs, func(i, j int) bool {
		if bs[i].Consumer != bs[j].Consumer {
			return bs[i].Consumer < bs[j].Consumer
		}
		return bs[i].Capability < bs[j].Capability
	})
}

func (m *Manager) bindingsSnapshot() []Binding {
	m.bmu.RLock()
	defer m.bmu.RUnlock()
	return m.bindings
}

func findBinding(bs []Binding, consumer, key string) (Binding, bool) {
	for _, b := range bs {
		if b.Consumer == consumer && b.Capability == key {
			return b, true
		}
	}
	return Binding{}, false
}

func isVerified(t plugin.Trust) bool { return t == plugin.TrustVerified || t == plugin.TrustFirstParty }

// requirementOf returns the minor floor and optionality of rec's requirement for key.
func requirementOf(man manifest.Manifest, key string) (floor int, optional, ok bool) {
	for _, q := range man.Requires {
		if r, err := manifest.ParseCapRef(q.Capability); err == nil && r.Key() == key {
			return r.Minor, q.Optional, true
		}
	}
	return 0, false, false
}

// records is every installed and dev plugin, sorted by id, with override standing in for its stored record.
type records struct {
	list    []plugin.Installed
	byID    map[string]plugin.Installed
	skipped map[string]bool
}

func (m *Manager) records(override *plugin.Installed) (records, error) {
	recs, skipped, err := m.d.Store.ListSkipped()
	if err != nil {
		return records{}, err
	}
	m.rmu.RLock()
	for _, s := range m.dev {
		recs = append(recs, s.rec)
	}
	m.rmu.RUnlock()
	if override != nil {
		replaced := false
		for i := range recs {
			if recs[i].ID == override.ID {
				recs[i], replaced = *override, true
			}
		}
		if !replaced {
			recs = append(recs, *override)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
	r := records{list: recs, byID: make(map[string]plugin.Installed, len(recs)), skipped: map[string]bool{}}
	for _, id := range skipped {
		r.skipped[id] = true
	}
	for _, rec := range recs {
		r.byID[rec.ID] = rec
	}
	return r, nil
}

// contractFor loads rec's contract for key and checks it against the hash its manifest pins.
func (m *Manager) contractFor(rec plugin.Installed, key string) (capability.Contract, error) {
	if s, ok := m.devSession(rec.ID); ok {
		if c, ok := s.contracts[key]; ok {
			return c, nil
		}
		return capability.Contract{}, fmt.Errorf("plugin %s does not provide %s", rec.ID, key)
	}
	if !slices.Contains(rec.Manifest.Provides, key) {
		return capability.Contract{}, fmt.Errorf("plugin %s does not provide %s", rec.ID, key)
	}
	b, err := m.d.Store.ReadFile(rec.ID, rec.Version, "contracts/"+key+".json", capability.MaxContractBytes)
	if err != nil {
		return capability.Contract{}, fmt.Errorf("plugin %s: contract for %s: %w", rec.ID, key, err)
	}
	c, err := capability.ParseContract(b)
	if err != nil {
		return capability.Contract{}, fmt.Errorf("plugin %s: %w", rec.ID, err)
	}
	if want := rec.Manifest.Contracts[key]; c.Capability != key || want == "" || c.Hash() != want {
		return capability.Contract{}, fmt.Errorf("plugin %s: contract for %s does not match the hash pinned by the manifest", rec.ID, key)
	}
	return c, nil
}

func (m *Manager) catalog() capability.Catalog {
	if m.d.Catalog == nil {
		return nil
	}
	return m.d.Catalog()
}

// official reports whether rec's contract c counts as the registry's: signed by a verified provider or equal to the catalog entry.
func (m *Manager) official(rec plugin.Installed, key string, c capability.Contract) bool {
	switch {
	case isVerified(rec.Trust):
		return true
	case rec.Trust == plugin.TrustDev:
		return false
	}
	cat := m.catalog()
	if cat == nil {
		return false
	}
	_, h, ok := cat.Contract(key, c.Minor)
	return ok && h == c.Hash()
}

// candidates lists enabled providers of key (other than consumer) whose contract is intact and at least floor.
func (m *Manager) candidates(r records, consumer, key string, floor int, verifiedOnly bool) []string {
	var out []string
	for _, p := range r.list {
		if p.ID == consumer || p.State != plugin.StateEnabled || (verifiedOnly && !isVerified(p.Trust)) {
			continue
		}
		if c, err := m.contractFor(p, key); err == nil && c.Minor >= floor {
			out = append(out, p.ID)
		}
	}
	return out
}

// unboundState explains why consumer's requirement for key has no usable binding.
func (m *Manager) unboundState(r records, consumer, key string, floor int) (state, reason string) {
	if len(m.candidates(r, consumer, key, floor, false)) > 0 {
		return plugin.ReqChoose, key + " is not available: choose a provider"
	}
	for _, p := range r.list {
		if p.ID == consumer || !slices.Contains(p.Manifest.Provides, key) {
			continue
		}
		if p.State != plugin.StateEnabled {
			return plugin.ReqUnbound, fmt.Sprintf("provider %s is disabled", p.ID)
		}
		c, err := m.contractFor(p, key)
		if err != nil {
			return plugin.ReqUnbound, err.Error()
		}
		return plugin.ReqUnbound, tooOld(key, c.Minor, floor)
	}
	return plugin.ReqUnbound, key + " is not available: no provider installed"
}

func tooOld(key string, have, floor int) string {
	major := 0
	if r, err := manifest.ParseCapKey(key); err == nil {
		major = r.Major
	}
	return fmt.Sprintf("provider implements %s.%d, method needs %d.%d", key, have, major, floor)
}

// resolveBindingsLocked binds, rebinds and unbinds requirements as providers come and go; opMu must be held.
func (m *Manager) resolveBindingsLocked(actor, via string) { m.resolveWith(actor, via, nil) }

type bindNote struct{ action, consumer, detail string }

// ensureBindings retries loading a bindings file that failed to read; opMu must be held.
func (m *Manager) ensureBindings() error {
	m.bmu.RLock()
	err := m.bindErr
	m.bmu.RUnlock()
	if err == nil {
		return nil
	}
	return m.loadBindings()
}

func (m *Manager) loadBindings() error {
	bs, err := m.d.Store.LoadBindings()
	if errors.Is(err, errBindingsCorrupt) {
		m.d.Log.Warnf("plugins: %v; starting with no bindings", err)
		m.audit("system", "system", "plugin.unbind", "", "", err.Error())
		bs, err = nil, nil
	}
	m.bmu.Lock()
	defer m.bmu.Unlock()
	m.bindErr = err
	if err != nil {
		m.d.Log.Errorf("plugins: bindings unavailable: %v", err)
		return err
	}
	m.bindings = bs
	return nil
}

// planBindings computes the bindings that should hold given r, without saving anything.
func (m *Manager) planBindings(r records, old []Binding) (next []Binding, notes []bindNote) {
	seen := map[[2]string]bool{}
	for _, c := range r.list {
		for _, q := range c.Manifest.Requires {
			ref, err := manifest.ParseCapRef(q.Capability)
			if err != nil {
				continue
			}
			key := ref.Key()
			seen[[2]string{c.ID, key}] = true
			cur, has := findBinding(old, c.ID, key)
			if has {
				p, ok := r.byID[cur.Provider]
				switch {
				case !ok && r.skipped[cur.Provider]:
					next = append(next, cur)
					continue
				case ok && slices.Contains(p.Manifest.Provides, key) && (cur.Manual || isVerified(p.Trust)):
					next = append(next, cur)
					continue
				}
			}
			if ids := m.candidates(r, c.ID, key, ref.Minor, true); len(ids) == 1 {
				next = append(next, Binding{Consumer: c.ID, Capability: key, Provider: ids[0], At: m.now()})
				if has {
					notes = append(notes, bindNote{"plugin.rebind", c.ID, fmt.Sprintf("%s: %s -> %s", key, cur.Provider, ids[0])})
				} else {
					notes = append(notes, bindNote{"plugin.bind", c.ID, fmt.Sprintf("%s -> %s (auto)", key, ids[0])})
				}
			} else if has {
				notes = append(notes, bindNote{"plugin.unbind", c.ID, fmt.Sprintf("%s: %s is gone", key, cur.Provider)})
			}
		}
	}
	for _, b := range old {
		if seen[[2]string{b.Consumer, b.Capability}] {
			continue
		}
		if r.skipped[b.Consumer] {
			next = append(next, b)
			continue
		}
		notes = append(notes, bindNote{"plugin.unbind", b.Consumer, fmt.Sprintf("%s: no longer required", b.Capability)})
	}
	sortBindings(next)
	return next, notes
}

func (m *Manager) resolveWith(actor, via string, override *plugin.Installed) {
	if err := m.ensureBindings(); err != nil {
		return
	}
	r, err := m.records(override)
	if err != nil {
		m.d.Log.Errorf("plugins: bindings: %v", err)
		return
	}
	old := m.bindingsSnapshot()
	next, notes := m.planBindings(r, old)
	if slices.EqualFunc(old, next, Binding.equal) {
		return
	}
	if err := m.d.Store.SaveBindings(next); err != nil {
		m.d.Log.Errorf("plugins: save bindings: %v", err)
		return
	}
	m.bmu.Lock()
	m.bindings = next
	m.bmu.Unlock()
	for _, n := range notes {
		ver := ""
		if rec, ok := r.byID[n.consumer]; ok {
			ver = rec.Version
		}
		m.audit(actor, via, n.action, n.consumer, ver, n.detail)
	}
}

// Bind implements plugin.Lifecycle.
func (m *Manager) Bind(req plugin.BindRequest) error {
	ref, err := manifest.ParseCapKey(req.Capability)
	if err != nil {
		return err
	}
	key := ref.Key()
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.ensureBindings(); err != nil {
		return err
	}
	if req.Consumer == req.Provider {
		return fmt.Errorf("plugin %s cannot provide to itself", req.Consumer)
	}
	cons, ok := m.installed(req.Consumer)
	if !ok {
		return fmt.Errorf("%w: %s", protocol.ErrNotFound, req.Consumer)
	}
	floor, _, ok := requirementOf(cons.Manifest, key)
	if !ok {
		return fmt.Errorf("plugin %s does not require %s", req.Consumer, key)
	}
	prov, ok := m.installed(req.Provider)
	if !ok {
		return fmt.Errorf("%w: %s", protocol.ErrNotFound, req.Provider)
	}
	if prov.State != plugin.StateEnabled {
		return fmt.Errorf("%w: provider %s is disabled", protocol.ErrUnavailable, prov.ID)
	}
	c, err := m.contractFor(prov, key)
	if err != nil {
		return err
	}
	if c.Minor < floor {
		return fmt.Errorf("%w: %s", protocol.ErrUnavailable, tooOld(key, c.Minor, floor))
	}
	old := m.bindingsSnapshot()
	next := make([]Binding, 0, len(old)+1)
	detail := fmt.Sprintf("%s -> %s (manual)", key, req.Provider)
	for _, b := range old {
		if b.Consumer != req.Consumer || b.Capability != key {
			next = append(next, b)
		} else if b.Provider != req.Provider {
			detail = fmt.Sprintf("%s -> %s (manual, from=%s)", key, req.Provider, b.Provider)
		}
	}
	next = append(next, Binding{Consumer: req.Consumer, Capability: key, Provider: req.Provider, Manual: true, BoundUnofficial: !m.official(prov, key, c),
		ContractHash: c.Hash(), ProviderReads: readPerms(prov.Granted), At: m.now()})
	sortBindings(next)
	if err := m.d.Store.SaveBindings(next); err != nil {
		return err
	}
	m.bmu.Lock()
	m.bindings = next
	m.bmu.Unlock()
	m.audit(req.Actor, req.Via, "plugin.bind", req.Consumer, cons.Version, detail)
	return nil
}

// Resolve implements capability.Resolver.
func (m *Manager) Resolve(consumer, ref string) (capability.Bound, error) {
	r, err := manifest.ParseCapRef(ref)
	if err != nil {
		return capability.Bound{}, err
	}
	key := r.Key()
	cons, ok := m.installed(consumer)
	if !ok {
		return capability.Bound{}, fmt.Errorf("%w: %s", protocol.ErrNotFound, consumer)
	}
	floor, _, ok := requirementOf(cons.Manifest, key)
	if !ok {
		return capability.Bound{}, fmt.Errorf("%w: %s does not require %s", protocol.ErrPermissionDenied, consumer, key)
	}
	floor = max(floor, r.Minor)
	unavailable := func(format string, a ...any) (capability.Bound, error) {
		return capability.Bound{}, fmt.Errorf("%w: %s", protocol.ErrUnavailable, fmt.Sprintf(format, a...))
	}
	b, bound := findBinding(m.bindingsSnapshot(), consumer, key)
	prov, have := m.installed(b.Provider)
	if !bound || !have {
		recs, err := m.records(nil)
		if err != nil {
			return capability.Bound{}, err
		}
		_, reason := m.unboundState(recs, consumer, key, floor)
		return unavailable("%s", reason)
	}
	who := func() string {
		if isVerified(prov.Trust) {
			return "provider " + prov.ID
		}
		if c, err := m.contractFor(prov, key); err == nil && m.official(prov, key, c) {
			return "provider " + prov.ID
		}
		return "the provider"
	}
	if prov.State != plugin.StateEnabled {
		return unavailable("%s is disabled", who())
	}
	if _, dev := m.devSession(prov.ID); !dev {
		if running, _ := m.running(prov.ID); !running {
			return unavailable("%s is not running", who())
		}
	}
	c, err := m.contractFor(prov, key)
	if err != nil {
		if isVerified(prov.Trust) {
			return unavailable("%v", err)
		}
		return unavailable("the provider's contract is unusable")
	}
	if c.Minor < floor {
		return unavailable("%s", tooOld(key, c.Minor, floor))
	}
	return capability.Bound{Provider: prov.ID, Contract: c, Official: m.official(prov, key, c), Explicit: b.explicitFor(prov, c),
		ProviderGranted: slices.Clone(prov.Granted)}, nil
}

// checkRequires refuses to enable rec while a mandatory requirement is unbound or bound to an unusable contract; plan is the dry-run binding set.
func (m *Manager) checkRequires(rec plugin.Installed, r records, plan []Binding) error {
	for _, q := range rec.Manifest.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil || q.Optional {
			continue
		}
		key := ref.Key()
		refuse := func(reason string) error {
			return fmt.Errorf("%w: %s needs %s: %s", protocol.ErrUnavailable, rec.ID, q.Capability, reason)
		}
		b, ok := findBinding(plan, rec.ID, key)
		if !ok {
			_, reason := m.unboundState(r, rec.ID, key, ref.Minor)
			return refuse(reason)
		}
		prov, ok := r.byID[b.Provider]
		if !ok {
			continue
		}
		c, err := m.contractFor(prov, key)
		if err != nil {
			return refuse(err.Error())
		}
		if c.Minor < ref.Minor {
			return refuse(tooOld(key, c.Minor, ref.Minor))
		}
	}
	return nil
}

// checkEnableRequires runs the dry-run binding gate for next; pending says next replaces its stored record.
func (m *Manager) checkEnableRequires(next plugin.Installed, pending bool) error {
	var override *plugin.Installed
	if pending {
		override = &next
	}
	if err := m.ensureBindings(); err != nil {
		return err
	}
	recs, err := m.records(override)
	if err != nil {
		return err
	}
	plan, _ := m.planBindings(recs, m.bindingsSnapshot())
	return m.checkRequires(next, recs, plan)
}

// capStatus fills the Requires and Provides views of a plugin's status.
func (m *Manager) capStatus(rec plugin.Installed, st *plugin.Status, recs *records) {
	if len(rec.Manifest.Requires) == 0 && len(rec.Manifest.Provides) == 0 {
		return
	}
	bs := m.bindingsSnapshot()
	used := map[string]capability.Bound{}
	defer func() {
		st.ConsentNotes = ConsentLines(rec.Manifest, used, func(id string) string {
			if p, ok := m.installed(id); ok {
				return p.Manifest.Name
			}
			return ""
		})
	}()
	if recs == nil && len(rec.Manifest.Requires) > 0 {
		all, _ := m.records(nil)
		recs = &all
	}
	for _, q := range rec.Manifest.Requires {
		ref, err := manifest.ParseCapRef(q.Capability)
		if err != nil {
			continue
		}
		key := ref.Key()
		rs := plugin.RequirementStatus{Capability: q.Capability, Optional: q.Optional}
		b, bound := findBinding(bs, rec.ID, key)
		prov, have := m.installed(b.Provider)
		if !bound || !have {
			rs.State, _ = m.unboundState(*recs, rec.ID, key, ref.Minor)
			st.Requires = append(st.Requires, rs)
			continue
		}
		rs.Provider, rs.Unverified = prov.ID, !isVerified(prov.Trust)
		c, err := m.contractFor(prov, key)
		if err == nil {
			rs.Title = c.Title
		}
		switch {
		case prov.State != plugin.StateEnabled:
			rs.State = plugin.ReqProviderDisabled
		case err != nil:
			rs.State = plugin.ReqUnbound
		case c.Minor < ref.Minor:
			rs.State = plugin.ReqTooOld
		default:
			rs.State = plugin.ReqBound
			used[key] = capability.Bound{Provider: prov.ID, Contract: c}
		}
		st.Requires = append(st.Requires, rs)
	}
	for _, key := range rec.Manifest.Provides {
		ps := plugin.ProvideStatus{Capability: key}
		if c, err := m.contractFor(rec, key); err == nil {
			ps.Title = c.Title
			ps.Minor, ps.Official = c.Minor, m.official(rec, key, c)
			ps.Compared = ps.Official || m.catalog() != nil
			used[key] = capability.Bound{Provider: rec.ID, Contract: c}
		}
		for _, b := range bs {
			if b.Provider == rec.ID && b.Capability == key {
				ps.Consumers = append(ps.Consumers, b.Consumer)
			}
		}
		st.Provides = append(st.Provides, ps)
	}
}

// startOrder sorts recs by id, then moves each provider ahead of the consumers bound to it; cycles fall back to id order.
func startOrder(recs []plugin.Installed, bs []Binding) []plugin.Installed {
	rest := slices.Clone(recs)
	sort.Slice(rest, func(i, j int) bool { return rest[i].ID < rest[j].ID })
	present := map[string]bool{}
	for _, r := range rest {
		present[r.ID] = true
	}
	deps := map[string]map[string]bool{}
	for _, b := range bs {
		if b.Consumer != b.Provider && present[b.Consumer] && present[b.Provider] {
			if deps[b.Consumer] == nil {
				deps[b.Consumer] = map[string]bool{}
			}
			deps[b.Consumer][b.Provider] = true
		}
	}
	done := map[string]bool{}
	out := make([]plugin.Installed, 0, len(rest))
	for len(rest) > 0 {
		pick := 0
		for i, r := range rest {
			ready := true
			for d := range deps[r.ID] {
				ready = ready && done[d]
			}
			if ready {
				pick = i
				break
			}
		}
		done[rest[pick].ID] = true
		out = append(out, rest[pick])
		rest = slices.Delete(rest, pick, pick+1)
	}
	return out
}
