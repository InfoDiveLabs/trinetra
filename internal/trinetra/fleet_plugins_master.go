package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const pluginOfferTTL = 24 * time.Hour

type pluginOfferState struct {
	offer   fleet.PluginOffer
	path    string
	expires time.Time
}

type pluginPusher struct {
	lifecycle func() plugin.Lifecycle
	nodes     func() []fleet.Node
	push      func(nodeID string, f fleet.Frame) bool
	connected func(nodeID string) bool
	audit     *auditLog
	configFor func(id string) map[string]string
	now       func() time.Time

	mu      sync.Mutex
	offers  map[string]map[string]*pluginOfferState
	removes map[string]map[string]fleet.PluginRemove
	states  map[string]map[string]plugin.NodeState
	revoked []plugin.Revocation

	statePath string
	log       errlog.Logger
}

func newPluginPusher(lifecycle func() plugin.Lifecycle, nodes func() []fleet.Node, push func(string, fleet.Frame) bool,
	connected func(string) bool, audit *auditLog, configFor func(string) map[string]string, now func() time.Time) *pluginPusher {
	if now == nil {
		now = time.Now
	}
	return &pluginPusher{lifecycle: lifecycle, nodes: nodes, push: push, connected: connected, audit: audit, configFor: configFor, now: now,
		offers: map[string]map[string]*pluginOfferState{}, removes: map[string]map[string]fleet.PluginRemove{},
		states: map[string]map[string]plugin.NodeState{}}
}

func (p *pluginPusher) resolveTargets(req plugin.PushRequest) ([]fleet.Node, error) {
	all := p.nodes()
	seen := map[string]bool{}
	var out []fleet.Node
	add := func(n fleet.Node) {
		if !seen[n.ID] {
			seen[n.ID] = true
			out = append(out, n)
		}
	}
	for _, want := range req.Nodes {
		if want == protocol.SelfNodeID {
			continue
		}
		found := false
		for _, n := range all {
			if n.ID == want || strings.EqualFold(n.Name, want) {
				if n.Revoked {
					return nil, fmt.Errorf("node %s is revoked", want)
				}
				add(n)
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown node %q", want)
		}
	}
	if req.Tag != "" {
		for _, n := range all {
			if !n.Revoked && slices.Contains(n.Tags, req.Tag) {
				add(n)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no target nodes: give --nodes or a --tag that matches at least one node")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func samePermissions(a, b []manifest.Permission) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// Push offers (or removes) a plugin on the target nodes.
func (p *pluginPusher) Push(req plugin.PushRequest) (plugin.PushResult, error) {
	if !manifest.IDPattern.MatchString(req.ID) {
		return plugin.PushResult{}, fmt.Errorf("invalid plugin id %q", req.ID)
	}
	if req.Preview && !req.Remove {
		return p.previewDeps(req)
	}
	targets, err := p.resolveTargets(req)
	if err != nil {
		return plugin.PushResult{}, err
	}
	if req.Remove {
		return p.pushRemove(req, targets)
	}
	lc := p.lifecycle()
	if lc == nil {
		return plugin.PushResult{}, protocol.ErrUnavailable
	}
	st, err := lc.Get(req.ID)
	if err != nil {
		return plugin.PushResult{}, err
	}
	switch st.Trust {
	case plugin.TrustVerified:
	case plugin.TrustUnverified:
		if !req.AcknowledgedRisk {
			return plugin.PushResult{}, errors.New("pushing an unverified plugin requires acknowledging the risk")
		}
		if !samePermissions(req.Accepted, st.Manifest.Permissions) {
			return plugin.PushResult{}, errors.New("pushing an unverified plugin requires accepting every permission it declares")
		}
	default:
		return plugin.PushResult{}, fmt.Errorf("%s plugins cannot be pushed", st.Trust)
	}
	top := manifest.MaxTier(st.Manifest.Permissions)
	if st.Trust == plugin.TrustUnverified && top >= manifest.TierHigh && req.TypedID != req.ID {
		return plugin.PushResult{}, fmt.Errorf("%w: type the plugin id %q to confirm", protocol.ErrConsentRequired, req.ID)
	}
	if err := manifest.CheckTargets(st.Manifest.Permissions, req.Targets); err != nil {
		return plugin.PushResult{}, err
	}
	pkg, err := lc.PackageFile(req.ID)
	if err != nil {
		return plugin.PushResult{}, err
	}
	if pkg.Size <= 0 || pkg.Size > fleet.MaxPluginPackage {
		return plugin.PushResult{}, fmt.Errorf("package size %d is outside the pushable range", pkg.Size)
	}
	targets, tooOld := splitByMinTrinetra(targets, st.Manifest.MinTrinetra)
	if len(targets) == 0 {
		return plugin.PushResult{}, errors.New(needsMsg(st.Manifest.MinTrinetra, tooOld[0].Version))
	}
	names := make([]string, len(targets))
	for i, n := range targets {
		names[i] = n.Name
	}
	now := p.now()
	var depPkgs []depPackage
	deps, err := p.providerDeps(lc, st, 0, []string{req.ID}, names, now.Unix(), req, &depPkgs)
	if err != nil {
		return plugin.PushResult{}, err
	}
	depSteps := stepsOf(depPkgs)
	depsDigest := ""
	if len(depSteps) > 0 {
		depsDigest = plugin.DepsDigest(depSteps)
		switch {
		case req.DepsDigest == "":
			ids := make([]string, len(depSteps))
			for i, d := range depSteps {
				ids[i] = d.ID
			}
			return plugin.PushResult{}, fmt.Errorf("pushing %s also installs %s on each node; confirm them first", req.ID, strings.Join(ids, ", "))
		case req.DepsDigest != depsDigest:
			return plugin.PushResult{}, errors.New("providers changed; review again")
		}
	}
	offer := fleet.PluginOffer{Deps: deps,
		ID: req.ID, Version: st.Version, SHA256: pkg.SHA256, Size: pkg.Size, Trust: st.Trust,
		Consent: plugin.ConsentRecord{Time: now.Unix(), Actor: req.Actor, Via: req.Via, Version: st.Version,
			Permissions: st.Manifest.Permissions, Unverified: st.Trust == plugin.TrustUnverified, Nodes: names,
			Digest: plugin.ConsentDigest(st.Manifest, st.Manifest.Permissions, pkg.SHA256)},
	}
	if st.Trust == plugin.TrustUnverified {
		offer.Consent.Permissions = req.Accepted
	}
	offer.Consent.Scope = offer.Consent.Scope.WithTargets(req.Targets)
	res := plugin.PushResult{Deps: depSteps, DepsDigest: depsDigest}
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, n := range tooOld {
			ns := plugin.NodeState{Node: n.ID, NodeName: n.Name, Version: st.Version, Phase: phaseFailed, Error: needsMsg(st.Manifest.MinTrinetra, n.Version)}
			p.setStateLocked(req.ID, ns)
			res.Targets = append(res.Targets, ns)
		}
		for _, n := range targets {
			if p.offers[n.ID] == nil {
				p.offers[n.ID] = map[string]*pluginOfferState{}
			}
			for sha, o := range p.offers[n.ID] {
				if o.offer.ID == req.ID {
					delete(p.offers[n.ID], sha)
				}
			}
			delete(p.removes[n.ID], req.ID)
			for _, d := range depPkgs {
				for sha, o := range p.offers[n.ID] {
					if o.offer.ID == d.offer.ID {
						delete(p.offers[n.ID], sha)
					}
				}
				p.offers[n.ID][d.offer.SHA256] = &pluginOfferState{offer: d.offer, path: d.path, expires: now.Add(pluginOfferTTL)}
			}
			p.offers[n.ID][pkg.SHA256] = &pluginOfferState{offer: offer, path: pkg.Path, expires: now.Add(pluginOfferTTL)}
			ns := plugin.NodeState{Node: n.ID, NodeName: n.Name, Version: st.Version, Phase: phaseOffered, Size: pkg.Size}
			p.setStateLocked(req.ID, ns)
			res.Targets = append(res.Targets, ns)
		}
		p.saveLocked()
	}()
	for _, n := range targets {
		p.sendOffer(n.ID, offer)
	}
	detail := fmt.Sprintf("version %s to %s via %s", st.Version, strings.Join(names, ","), req.Via)
	for _, d := range depSteps {
		detail += fmt.Sprintf("; also installs %s %s (%s)", d.ID, d.Version, permNames(d.Permissions))
	}
	_ = p.audit.Append(req.Actor, "fleet.plugin.push", req.ID, detail, now.Unix())
	return res, nil
}

func needsMsg(min, have string) string {
	if have == "" {
		have = "an unknown version"
	}
	return fmt.Sprintf("needs Trinetra %s or newer (node runs %s)", min, have)
}

// splitByMinTrinetra separates the nodes that run at least min from those that do not or report no version.
func splitByMinTrinetra(nodes []fleet.Node, min string) (ok, old []fleet.Node) {
	need, err := update.ParseVersion(min)
	if min == "" || err != nil {
		return nodes, nil
	}
	for _, n := range nodes {
		have, err := update.ParseVersion(n.Version)
		if n.Version != "dev" && (err != nil || update.CompareVersions(have, need) < 0) {
			old = append(old, n)
			continue
		}
		ok = append(ok, n)
	}
	return ok, old
}

func scopeDetails(mf manifest.Manifest) []string {
	var out []string
	for _, l := range plugin.ConsentLines(mf, mf.Permissions) {
		for _, d := range l.Details {
			out = append(out, l.Name+": "+d)
		}
	}
	for _, l := range plugin.PlacementLabels(mf) {
		out = append(out, "appears in "+l)
	}
	return out
}

type depPackage struct {
	offer fleet.PluginOffer
	path  string
	step  plugin.PlanStep
}

func stepsOf(pkgs []depPackage) []plugin.PlanStep {
	var out []plugin.PlanStep
	for _, d := range pkgs {
		if !slices.ContainsFunc(out, func(s plugin.PlanStep) bool { return s.ID == d.step.ID }) {
			out = append(out, d.step)
		}
	}
	return out
}

// previewDeps reports the providers a push of req.ID would also install, without sending anything.
func (p *pluginPusher) previewDeps(req plugin.PushRequest) (plugin.PushResult, error) {
	lc := p.lifecycle()
	if lc == nil {
		return plugin.PushResult{}, protocol.ErrUnavailable
	}
	st, err := lc.Get(req.ID)
	if err != nil {
		return plugin.PushResult{}, err
	}
	var pkgs []depPackage
	if _, err := p.providerDeps(lc, st, 0, []string{req.ID}, nil, 0, req, &pkgs); err != nil {
		return plugin.PushResult{}, err
	}
	steps := stepsOf(pkgs)
	res := plugin.PushResult{Deps: steps}
	if len(steps) > 0 {
		res.DepsDigest = plugin.DepsDigest(steps)
	}
	return res, nil
}

// providerDeps builds the offers for the verified providers st's mandatory requirements are bound to, nested to the resolve depth; it refuses a requirement that is unbound or bound to a community provider.
func (p *pluginPusher) providerDeps(lc plugin.Lifecycle, st plugin.Status, depth int, chain, nodes []string, now int64, req plugin.PushRequest, out *[]depPackage) ([]fleet.PluginOffer, error) {
	var deps []fleet.PluginOffer
	for _, rs := range st.Requires {
		if rs.Optional {
			continue
		}
		ref, err := manifest.ParseCapRef(rs.Capability)
		if err != nil {
			return nil, err
		}
		key := ref.Key()
		switch {
		case rs.State != plugin.ReqBound || rs.Provider == "":
			return nil, fmt.Errorf("%s needs %s but no provider is bound on this node; bind one before pushing", st.ID, key)
		case rs.Unverified:
			return nil, fmt.Errorf("%s uses %s from %s, a community provider; fleet push only carries verified providers", st.ID, key, rs.Provider)
		case slices.Contains(chain, rs.Provider):
			return nil, fmt.Errorf("requirement cycle through %s", rs.Provider)
		case depth >= capability.MaxResolveDepth:
			return nil, fmt.Errorf("requirements of %s nest deeper than %d levels", chain[0], capability.MaxResolveDepth)
		}
		if i := slices.IndexFunc(deps, func(d fleet.PluginOffer) bool { return d.ID == rs.Provider }); i >= 0 {
			continue
		}
		ps, err := lc.Get(rs.Provider)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", rs.Provider, err)
		}
		if ps.Trust != plugin.TrustVerified || ps.State != plugin.StateEnabled {
			return nil, fmt.Errorf("provider %s of %s must be verified and enabled to be pushed", rs.Provider, key)
		}
		pkg, err := lc.PackageFile(rs.Provider)
		if err != nil {
			return nil, err
		}
		if pkg.Size <= 0 || pkg.Size > fleet.MaxPluginPackage {
			return nil, fmt.Errorf("package size %d of %s is outside the pushable range", pkg.Size, rs.Provider)
		}
		sub, err := p.providerDeps(lc, ps, depth+1, append(slices.Clone(chain), rs.Provider), nodes, now, req, out)
		if err != nil {
			return nil, err
		}
		o := fleet.PluginOffer{ID: ps.ID, Version: ps.Version, SHA256: pkg.SHA256, Size: pkg.Size, Trust: ps.Trust, For: rs.Capability, Deps: sub,
			Consent: plugin.ConsentRecord{Time: now, Actor: req.Actor, Via: req.Via, Version: ps.Version, Permissions: ps.Manifest.Permissions, Nodes: nodes,
				Digest: plugin.ConsentDigest(ps.Manifest, ps.Manifest.Permissions, pkg.SHA256)}}
		deps = append(deps, o)
		*out = append(*out, depPackage{offer: o, path: pkg.Path, step: plugin.PlanStep{ID: ps.ID, Name: ps.Manifest.Name, Version: ps.Version,
			Trust: ps.Trust, Permissions: ps.Manifest.Permissions, For: st.ID, SHA256: pkg.SHA256, Details: scopeDetails(ps.Manifest),
			ConsentDigest: plugin.ConsentDigest(ps.Manifest, ps.Manifest.Permissions, pkg.SHA256)}})
	}
	return deps, nil
}

func (p *pluginPusher) pushRemove(req plugin.PushRequest, targets []fleet.Node) (plugin.PushResult, error) {
	rm := fleet.PluginRemove{ID: req.ID, Reason: "removed by " + req.Actor}
	names := make([]string, len(targets))
	res := plugin.PushResult{}
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for i, n := range targets {
			names[i] = n.Name
			for sha, o := range p.offers[n.ID] {
				if o.offer.ID == req.ID {
					delete(p.offers[n.ID], sha)
				}
			}
			if p.removes[n.ID] == nil {
				p.removes[n.ID] = map[string]fleet.PluginRemove{}
			}
			p.removes[n.ID][req.ID] = rm
			ns := plugin.NodeState{Node: n.ID, NodeName: n.Name, Phase: phaseOffered}
			p.setStateLocked(req.ID, ns)
			res.Targets = append(res.Targets, ns)
		}
		p.saveLocked()
	}()
	for _, n := range targets {
		p.sendRemove(n.ID, rm)
	}
	_ = p.audit.Append(req.Actor, "fleet.plugin.remove", req.ID, fmt.Sprintf("from %s via %s", strings.Join(names, ","), req.Via), p.now().Unix())
	return res, nil
}

func (p *pluginPusher) setStateLocked(id string, ns plugin.NodeState) {
	if p.states[id] == nil {
		p.states[id] = map[string]plugin.NodeState{}
	}
	p.states[id][ns.Node] = ns
}

func (p *pluginPusher) sendOffer(nodeID string, o fleet.PluginOffer) {
	if p.configFor != nil {
		o.Config = p.configFor(o.ID)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return
	}
	p.push(nodeID, fleet.Frame{Type: fleet.FramePluginOffer, Data: b})
}

func (p *pluginPusher) sendRemove(nodeID string, r fleet.PluginRemove) {
	if b, err := json.Marshal(r); err == nil {
		p.push(nodeID, fleet.Frame{Type: fleet.FramePluginRemove, Data: b})
	}
}

// NodeStates reports the last known push state of plugin id on every node it was pushed to.
func (p *pluginPusher) NodeStates(id string) ([]plugin.NodeState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]plugin.NodeState, 0, len(p.states[id]))
	for _, s := range p.states[id] {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeName < out[j].NodeName })
	return out, nil
}

// Open serves the offered package to nodeID; it fails unless that node has an unexpired offer for sha.
func (p *pluginPusher) Open(nodeID, sha string) (io.ReadSeekCloser, int64, error) {
	p.mu.Lock()
	o := p.offers[nodeID][sha]
	if o != nil && !p.now().Before(o.expires) {
		delete(p.offers[nodeID], sha)
		p.saveLocked()
		o = nil
	}
	p.mu.Unlock()
	if o == nil {
		return nil, 0, errors.New("no outstanding offer")
	}
	f, err := os.Open(o.path)
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil || fi.Size() != o.offer.Size {
		f.Close()
		return nil, 0, errors.New("offered package changed on disk")
	}
	return f, fi.Size(), nil
}

// OnConnect re-sends offers and removals the node has not completed, and the known revocations.
func (p *pluginPusher) OnConnect(nodeID string) {
	now := p.now()
	var (
		offers  []fleet.PluginOffer
		removes []fleet.PluginRemove
		revoked []plugin.Revocation
	)
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		expired := false
		for sha, o := range p.offers[nodeID] {
			if !now.Before(o.expires) {
				delete(p.offers[nodeID], sha)
				expired = true
				continue
			}
			if o.offer.For != "" {
				continue
			}
			if ph := p.states[o.offer.ID][nodeID].Phase; ph == "" || ph == phaseOffered || ph == phaseDownloading {
				offers = append(offers, o.offer)
			}
		}
		for id, r := range p.removes[nodeID] {
			if p.states[id][nodeID].Phase != phaseRemoved {
				removes = append(removes, r)
			}
		}
		revoked = slices.Clone(p.revoked)
		if expired {
			p.saveLocked()
		}
	}()
	for _, o := range offers {
		p.sendOffer(nodeID, o)
	}
	for _, r := range removes {
		p.sendRemove(nodeID, r)
	}
	if len(revoked) > 0 {
		if b, err := json.Marshal(fleet.PluginRevoke{Revocations: revoked}); err == nil {
			p.push(nodeID, fleet.Frame{Type: fleet.FramePluginRevoke, Data: b})
		}
	}
}

// OnReport folds a child's plugin reports into the per-node push states.
func (p *pluginPusher) OnReport(nodeID string, reports []fleet.PluginReport) {
	if len(reports) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := false
	for _, r := range reports {
		prev, ok := p.states[r.ID][nodeID]
		if !ok {
			continue
		}
		next := prev
		next.Version, next.State, next.Phase = r.Version, r.State, r.Phase
		next.Received, next.Size, next.Error = r.Received, r.Size, r.Error
		if next != prev {
			p.setStateLocked(r.ID, next)
			changed = true
		}
	}
	if changed {
		p.saveLocked()
	}
}

// Revoke records revocations and sends them to every connected node.
func (p *pluginPusher) Revoke(revs []plugin.Revocation) {
	if len(revs) == 0 {
		return
	}
	p.mu.Lock()
	p.revoked = append(p.revoked, revs...)
	p.mu.Unlock()
	b, err := json.Marshal(fleet.PluginRevoke{Revocations: revs})
	if err != nil {
		return
	}
	for _, n := range p.nodes() {
		if p.connected(n.ID) {
			p.push(n.ID, fleet.Frame{Type: fleet.FramePluginRevoke, Data: b})
		}
	}
}

// masterPluginHooks lets startMaster install fleet hooks before the plugin subsystem is wired; each is a no-op until set.
type masterPluginHooks struct{ p atomic.Pointer[pluginPusher] }

var masterPlugins masterPluginHooks

// Open implements fleet.PluginPackageSource.
func (h *masterPluginHooks) Open(nodeID, sha string) (io.ReadSeekCloser, int64, error) {
	p := h.p.Load()
	if p == nil {
		return nil, 0, errors.New("plugin push is not available")
	}
	return p.Open(nodeID, sha)
}

func (h *masterPluginHooks) onConnect(nodeID string) {
	if p := h.p.Load(); p != nil {
		p.OnConnect(nodeID)
	}
}

func (h *masterPluginHooks) onReport(nodeID string, reports []fleet.PluginReport) {
	if p := h.p.Load(); p != nil {
		p.OnReport(nodeID, reports)
	}
}

// configStrings converts stored config values to the string form used by SetConfig: arrays are newline-joined.
func configStrings(values map[string]json.RawMessage) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for k, raw := range values {
		var s string
		var arr []string
		switch {
		case json.Unmarshal(raw, &s) == nil:
			out[k] = s
		case json.Unmarshal(raw, &arr) == nil:
			out[k] = strings.Join(arr, "\n")
		default:
			out[k] = string(raw)
		}
	}
	return out
}

type pluginOfferRecord struct {
	Offer   fleet.PluginOffer `json:"offer"`
	Path    string            `json:"path"`
	Expires int64             `json:"expires"`
}

type pluginPusherFileV1 struct {
	Offers  map[string]map[string]pluginOfferRecord  `json:"offers,omitempty"`
	Removes map[string]map[string]fleet.PluginRemove `json:"removes,omitempty"`
	States  map[string]map[string]plugin.NodeState   `json:"states,omitempty"`
}

// persistTo loads offers, removals and per-node push states from path and writes every later change back to it.
func (p *pluginPusher) persistTo(path string) error {
	b, err := os.ReadFile(path)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statePath = path
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var f pluginPusherFileV1
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	for node, byS := range f.Offers {
		for sha, r := range byS {
			if p.offers[node] == nil {
				p.offers[node] = map[string]*pluginOfferState{}
			}
			p.offers[node][sha] = &pluginOfferState{offer: r.Offer, path: r.Path, expires: time.Unix(r.Expires, 0)}
		}
	}
	for node, byID := range f.Removes {
		p.removes[node] = byID
	}
	for id, byNode := range f.States {
		p.states[id] = byNode
	}
	return nil
}

func (p *pluginPusher) saveLocked() {
	if p.statePath == "" {
		return
	}
	f := pluginPusherFileV1{Offers: map[string]map[string]pluginOfferRecord{}, Removes: p.removes, States: p.states}
	for node, byS := range p.offers {
		for sha, o := range byS {
			if f.Offers[node] == nil {
				f.Offers[node] = map[string]pluginOfferRecord{}
			}
			f.Offers[node][sha] = pluginOfferRecord{Offer: o.offer, Path: o.path, Expires: o.expires.Unix()}
		}
	}
	b, err := json.Marshal(f)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p.statePath), 0o700)
	}
	if err == nil {
		err = writeFileAtomicSynced(p.statePath, b, 0o600)
	}
	if err != nil {
		p.log.Errorf("plugin push: saving %s: %v", p.statePath, err)
	}
}
