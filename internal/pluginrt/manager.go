package pluginrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	maxFileBytes = 1 << 20
	fetchTimeout = 5 * time.Minute
)

// SocketRoot is the directory holding each plugin's runtime dir; tests point it at a short temp path.
var SocketRoot = "/run/trinetra-plugin"

// PluginSocketPath is where a sandboxed plugin serves core calls.
func PluginSocketPath(id string) string { return SocketRoot + "/" + id + "/plugin.sock" }

// SeriesForgetter is implemented by a HostRegistry that keeps per-plugin series state to drop on removal.
type SeriesForgetter interface {
	Forget(id string)
}

// Supervisor runs plugin processes (implemented in internal/trinetra).
type Supervisor interface {
	Start(rec plugin.Installed, binPath, token string) error
	Stop(id string) error
	Running(id string) (running bool, restarts int)
}

// Deps are the Manager's collaborators.
type Deps struct {
	Store           *Store
	Registry        func() plugin.Registry
	Host            func() plugin.HostRegistry
	Supervisor      Supervisor
	Fetch           func(ctx context.Context, url string) (io.ReadCloser, error)
	AllowUnverified func() bool
	// Policy returns the host's consent rules; nil means unverified plugins up to high risk when AllowUnverified says so, and no pushed control.
	Policy       func() EnablePolicy
	CoreVersion  string
	GOOS, GOARCH string
	Now          func() time.Time
	Validate     func(*manifest.ConfigSchema, map[string]json.RawMessage) manifest.FieldErrors
	Coerce       func(*manifest.ConfigSchema, map[string]string) (map[string]json.RawMessage, manifest.FieldErrors)
	WithDefaults func(*manifest.ConfigSchema, map[string]json.RawMessage) map[string]json.RawMessage
	Redact       func(*manifest.ConfigSchema, map[string]json.RawMessage) (map[string]json.RawMessage, []string)
	Log          errlog.Logger
	// AllocateUID picks a per-plugin sandbox uid on hosts that jail plugins by namespace; nil or a zero result means none is needed.
	AllocateUID func(used func(uid int) bool) (int, error)
	// Catalog returns the cached capability catalog; nil or a nil result means none is cached.
	Catalog func() capability.Catalog
	// Isolation describes the isolation plugins run under, for status output.
	Isolation func() string
	// Unisolated reports whether plugins run with no isolation because the admin opted in.
	Unisolated func() bool
	// HostPolicy returns the admin's ceilings; nil means the defaults.
	HostPolicy func() HostPolicy
}

// Manager implements plugin.Lifecycle; Inventory() is its read view.
type Manager struct {
	d      Deps
	opMu   sync.Mutex
	rmu    sync.RWMutex
	tokens map[string]string
	dev    map[string]devSession

	bmu      sync.RWMutex
	bindings []Binding
	bindErr  error
}

var (
	_ plugin.Lifecycle    = (*Manager)(nil)
	_ capability.Resolver = (*Manager)(nil)
)

// NewManager returns a Manager over d.
func NewManager(d Deps) *Manager {
	if d.GOOS == "" {
		d.GOOS = goos()
	}
	if d.GOARCH == "" {
		d.GOARCH = goarch()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.AllowUnverified == nil {
		d.AllowUnverified = func() bool { return true }
	}
	if d.Policy == nil {
		allow := d.AllowUnverified
		d.Policy = func() EnablePolicy {
			return EnablePolicy{AllowUnverified: allow(), UnverifiedMaxRisk: manifest.TierHigh}
		}
	}
	if d.Registry == nil {
		d.Registry = func() plugin.Registry { return nil }
	}
	if d.Host == nil {
		d.Host = func() plugin.HostRegistry { return nil }
	}
	d.Store.SetPlatform(d.GOOS, d.GOARCH)
	m := &Manager{d: d, tokens: map[string]string{}, dev: map[string]devSession{}}
	_ = m.loadBindings()
	return m
}

func (m *Manager) reg() plugin.Registry {
	if m.d.Registry == nil {
		return nil
	}
	return m.d.Registry()
}

func (m *Manager) host() plugin.HostRegistry {
	if m.d.Host == nil {
		return nil
	}
	return m.d.Host()
}

func (m *Manager) now() int64 { return m.d.Now().Unix() }

func (m *Manager) audit(actor, via, action, id, version, detail string) {
	e := plugin.AuditEntry{TS: m.now(), Actor: actor, Via: via, Action: action, Plugin: id, Version: version, Detail: detail}
	if err := m.d.Store.AppendAudit(e); err != nil {
		m.d.Log.Errorf("plugins: audit %s %s: %v", action, id, err)
	}
}

func (m *Manager) binPath(rec plugin.Installed) string {
	return filepath.Join(m.d.Store.VersionDir(rec.ID, rec.Version), filepath.FromSlash(manifest.BinaryPath(m.d.GOOS, m.d.GOARCH, rec.ID)))
}

func (m *Manager) setToken(id, tok string) {
	m.rmu.Lock()
	m.tokens[id] = tok
	m.rmu.Unlock()
}

func (m *Manager) hostPolicy() HostPolicy {
	if m.d.HostPolicy == nil {
		return DefaultHostPolicy
	}
	return m.d.HostPolicy()
}

func (m *Manager) token(id string) (string, bool) {
	m.rmu.RLock()
	defer m.rmu.RUnlock()
	t, ok := m.tokens[id]
	return t, ok
}

// startLocked starts rec; it records a newly allocated sandbox uid in rec so the caller's later Save keeps it.
func (m *Manager) startLocked(rec *plugin.Installed) error {
	h := m.host()
	if h == nil {
		return protocol.ErrUnavailable
	}
	if m.d.Supervisor == nil {
		return protocol.ErrUnavailable
	}
	if err := CheckHostPolicy(rec.GrantedScope, m.hostPolicy()); err != nil {
		return err
	}
	if err := m.ensureSandboxUID(rec); err != nil {
		return err
	}
	tok, err := h.Register(rec.ID, rec.Granted, false)
	if err != nil {
		return err
	}
	if _, err := m.d.Store.WriteToken(rec.ID, tok); err != nil {
		h.Unregister(rec.ID)
		return err
	}
	if err := m.d.Supervisor.Start(*rec, m.binPath(*rec), tok); err != nil {
		h.Unregister(rec.ID)
		return err
	}
	m.setToken(rec.ID, tok)
	return nil
}

// ensureSandboxUID allocates rec's sandbox uid on first use and persists it by updating only that field of the stored record, never the caller's in-flight copy; removing the record frees it.
func (m *Manager) ensureSandboxUID(rec *plugin.Installed) error {
	if m.d.AllocateUID == nil || rec.SandboxUID != 0 {
		return nil
	}
	stored, err := m.d.Store.Load(rec.ID)
	if err != nil {
		return err
	}
	if stored.SandboxUID != 0 {
		rec.SandboxUID = stored.SandboxUID
		return nil
	}
	others, err := m.d.Store.List()
	if err != nil {
		return err
	}
	uid, err := m.d.AllocateUID(func(uid int) bool {
		for _, o := range others {
			if o.ID != rec.ID && o.SandboxUID == uid {
				return true
			}
		}
		return false
	})
	if err != nil || uid == 0 {
		return err
	}
	stored.SandboxUID = uid
	if err := m.d.Store.Save(stored); err != nil {
		return err
	}
	rec.SandboxUID = uid
	return nil
}

func (m *Manager) stopLocked(id string) {
	if m.d.Supervisor != nil {
		_ = m.d.Supervisor.Stop(id)
	}
	if h := m.host(); h != nil {
		h.Unregister(id)
	}
	m.rmu.Lock()
	delete(m.tokens, id)
	m.rmu.Unlock()
}

// StartEnabled starts every enabled plugin (daemon boot): fresh token via Host().Register, token file, Supervisor.Start.
func (m *Manager) StartEnabled() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	recs, err := m.d.Store.List()
	if err != nil {
		m.d.Log.Errorf("plugins: list: %v", err)
		return
	}
	m.resolveBindingsLocked("system", "system")
	var enabled []plugin.Installed
	for _, rec := range recs {
		if rec.State == plugin.StateFailed && (strings.HasPrefix(rec.Reason, ErrNoIsolation.Error()) || strings.HasPrefix(rec.Reason, PolicyReasonPrefix)) {
			rec.State, rec.Reason = plugin.StateEnabled, ""
			m.setStateLocked(rec, plugin.StateEnabled, "", "plugin.retry")
		}
		if rec.State == plugin.StateEnabled {
			enabled = append(enabled, rec)
		}
	}
	for _, rec := range startOrder(enabled, m.bindingsSnapshot()) {
		if err := protocol.HostAPICompatible(rec.Manifest.HostAPI); err != nil {
			m.setStateLocked(rec, plugin.StateIncompatible, err.Error(), "plugin.failed")
			continue
		}
		if r := m.reg(); r != nil {
			if reason, revoked := r.Revocation(rec.ID, rec.Version); revoked {
				m.setStateLocked(rec, plugin.StateRevoked, reason, "plugin.revoked")
				continue
			}
		}
		if err := m.startLocked(&rec); err != nil {
			m.d.Log.Warnf("plugins: start %s: %v", rec.ID, err)
			reason := "start: " + err.Error()
			if errors.Is(err, ErrHostPolicy) {
				reason = PolicyReasonPrefix + err.Error()
			}
			m.setStateLocked(rec, plugin.StateFailed, reason, "plugin.failed")
		}
	}
}

func (m *Manager) setStateLocked(rec plugin.Installed, st plugin.State, reason, action string) {
	rec.State, rec.Reason, rec.UpdatedAt = st, reason, m.now()
	if err := m.d.Store.Save(rec); err != nil {
		m.d.Log.Errorf("plugins: save %s: %v", rec.ID, err)
	}
	m.audit("system", "system", action, rec.ID, rec.Version, reason)
}

// StopAll stops every running plugin and releases their tokens.
func (m *Manager) StopAll() {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.rmu.RLock()
	ids := make([]string, 0, len(m.tokens))
	for id := range m.tokens {
		ids = append(ids, id)
	}
	m.rmu.RUnlock()
	for _, id := range ids {
		m.stopLocked(id)
	}
}

// ApplyRevocations disables matching plugins (state revoked, reason) and audits.
func (m *Manager) ApplyRevocations(rv []plugin.Revocation) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	recs, err := m.d.Store.List()
	if err != nil {
		return
	}
	for _, rec := range recs {
		for _, r := range rv {
			if !RevocationCovers(r, rec.ID, rec.Version) {
				continue
			}
			if rec.State == plugin.StateRevoked {
				break
			}
			m.stopLocked(rec.ID)
			if h := m.host(); h != nil {
				h.ResolveAll(rec.ID, "plugin revoked")
			}
			rec.Granted, rec.GrantedScope, rec.GrantedPlacements = nil, manifest.Scope{}, nil
			m.setStateLocked(rec, plugin.StateRevoked, r.Reason, "plugin.revoked")
			break
		}
	}
}

// MarkFailed sets state failed with reason (breaker trip).
func (m *Manager) MarkFailed(id, reason string) { m.MarkFailedIf(id, reason, nil) }

// MarkFailedIf is MarkFailed for the run current reports on; a nil current, or one still true under the lock, marks the plugin failed.
func (m *Manager) MarkFailedIf(id, reason string, current func() bool) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if current != nil && !current() {
		return
	}
	rec, err := m.d.Store.Load(id)
	if err != nil || rec.State != plugin.StateEnabled {
		return
	}
	if h := m.host(); h != nil {
		h.Unregister(id)
	}
	m.rmu.Lock()
	delete(m.tokens, id)
	m.rmu.Unlock()
	m.setStateLocked(rec, plugin.StateFailed, reason, "plugin.failed")
}

// RevocationCovers reports whether r revokes id at version, comparing versions semantically.
func RevocationCovers(r plugin.Revocation, id, version string) bool {
	if r.ID != id {
		return false
	}
	if len(r.Versions) == 0 {
		return true
	}
	for _, v := range r.Versions {
		if v == version || sameVersion(v, version) {
			return true
		}
	}
	return false
}

func sameVersion(a, b string) bool {
	va, ea := update.ParseVersion(a)
	vb, eb := update.ParseVersion(b)
	return ea == nil && eb == nil && update.CompareVersions(va, vb) == 0
}

// Install implements plugin.Lifecycle.
func (m *Manager) Install(req plugin.InstallRequest) (plugin.InstallResult, error) {
	pk, err := m.fetchAndVerify(req)
	if err != nil {
		return plugin.InstallResult{}, err
	}
	defer pk.cleanup()
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.commitInstall(req, pk)
}

type verified struct {
	pkg     Package
	trust   plugin.Trust
	source  string
	cleanup func()
}

func parseRef(ref string) (id, ver string) {
	id, ver, _ = strings.Cut(ref, "@")
	return
}

func (m *Manager) open(req plugin.InstallRequest) (rc io.ReadCloser, source, wantSHA string, fromRegistry bool, cancel func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	ref := req.Ref
	switch {
	case strings.HasPrefix(ref, "http://"):
		cancel()
		return nil, "", "", false, nil, errors.New("plugin install: refusing plain http:// sources; use https://")
	case strings.HasPrefix(ref, "https://"):
		if m.d.Fetch == nil {
			cancel()
			return nil, "", "", false, nil, protocol.ErrUnavailable
		}
		rc, err = m.d.Fetch(ctx, ref)
		return rc, "url:" + ref, "", false, cancel, err
	case filepath.IsAbs(ref):
		f, ferr := os.Open(ref)
		if ferr != nil {
			cancel()
			return nil, "", "", false, nil, ferr
		}
		if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
			f.Close()
			cancel()
			return nil, "", "", false, nil, fmt.Errorf("plugin install: %s is not a regular file", ref)
		}
		return f, "file:" + ref, "", false, cancel, nil
	}
	id, ver := parseRef(ref)
	if !manifest.IDPattern.MatchString(id) {
		cancel()
		return nil, "", "", false, nil, fmt.Errorf("plugin install: %q is not a plugin id, file path or https URL", ref)
	}
	r := m.reg()
	if r == nil {
		cancel()
		return nil, "", "", false, nil, protocol.ErrUnavailable
	}
	pr, rerr := r.Resolve(id, ver, m.d.GOOS, m.d.GOARCH)
	if rerr != nil {
		cancel()
		return nil, "", "", false, nil, rerr
	}
	if m.d.Fetch == nil {
		cancel()
		return nil, "", "", false, nil, protocol.ErrUnavailable
	}
	rc, err = m.d.Fetch(ctx, pr.URL)
	return rc, "registry", pr.SHA256, true, cancel, err
}

func (m *Manager) fetchAndVerify(req plugin.InstallRequest) (v *verified, err error) {
	rc, source, wantSHA, fromReg, cancel, err := m.open(req)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer rc.Close()
	stage, cleanup, err := m.d.Store.Staging()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	pkgDir := filepath.Join(stage, "pkg")
	if err = os.Mkdir(pkgDir, 0o755); err != nil {
		return nil, err
	}
	archive := filepath.Join(stage, ArchiveName)
	af, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	pkg, err := ReadPackage(io.TeeReader(rc, af), pkgDir)
	if cerr := af.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	pkg.Archive = archive
	for _, want := range []string{wantSHA, req.ExpectSHA256} {
		if want != "" && !strings.EqualFold(want, pkg.SHA256) {
			return nil, fmt.Errorf("plugin install: package sha256 %s does not match the expected %s", pkg.SHA256, want)
		}
	}
	hostFs := append(plugincheck.Manifest(pkg.Manifest, plugincheck.ModeHost), plugincheck.Caps(pkg.Manifest, pkg.Contracts, nil, plugincheck.ModeHost)...)
	if errs := plugincheck.Errors(hostFs, plugincheck.ModeHost); len(errs) > 0 {
		return nil, fmt.Errorf("plugin install: %s", errs[0])
	}
	if err = CheckHostPolicy(pkg.Manifest.Scope(), m.hostPolicy()); err != nil {
		return nil, fmt.Errorf("plugin install: %w", err)
	}
	if fromReg {
		if id, _ := parseRef(req.Ref); pkg.Manifest.ID != id {
			return nil, fmt.Errorf("plugin install: registry package contains %q, not %q", pkg.Manifest.ID, id)
		}
	}
	trust, err := Verify(pkg, m.reg(), m.d.GOOS, m.d.GOARCH, m.d.CoreVersion)
	if err != nil {
		return nil, err
	}
	if trust != plugin.TrustVerified {
		switch {
		case fromReg:
			return nil, fmt.Errorf("%w: registry package %s does not verify", protocol.ErrBadSignature, pkg.Manifest.ID)
		case req.RequireVerified:
			return nil, fmt.Errorf("%w: %s is not signed by a trusted key", protocol.ErrBadSignature, pkg.Manifest.ID)
		case !m.d.AllowUnverified():
			return nil, protocol.ErrUnverifiedDisallowed
		}
	}
	return &verified{pkg: pkg, trust: trust, source: source, cleanup: cleanup}, nil
}

// pushedControlRefused reports whether a fleet-driven install of mf can change the host and this node does not accept that.
func (m *Manager) pushedControlRefused(req plugin.InstallRequest, mf manifest.Manifest) bool {
	fleet := strings.HasPrefix(req.Via, "fleet:") || req.Consent != nil && strings.HasPrefix(req.Consent.Via, "fleet:")
	return fleet && manifest.MaxTier(mf.Permissions) >= manifest.TierHigh && !m.d.Policy().AcceptPushedControl
}

func (m *Manager) commitInstall(req plugin.InstallRequest, v *verified) (plugin.InstallResult, error) {
	mf := v.pkg.Manifest
	res := plugin.InstallResult{ID: mf.ID, Version: mf.Version, Trust: v.trust, Permissions: mf.Permissions}
	if _, dev := m.devSession(mf.ID); dev {
		return res, fmt.Errorf("plugin %s is attached in dev mode", mf.ID)
	}
	if m.pushedControlRefused(req, mf) {
		return res, fmt.Errorf("%w: %s", protocol.ErrPushedControl, PushedControlMsg)
	}
	cur, err := m.d.Store.Load(mf.ID)
	if err != nil && !errors.Is(err, protocol.ErrNotFound) {
		return res, err
	}
	known := err == nil
	pendingDiffers := known && cur.Pending != nil && cur.Pending.Version == mf.Version && cur.Pending.PackageSHA256 != v.pkg.SHA256
	if known && (pendingDiffers || cur.Version == mf.Version && cur.PackageSHA256 != v.pkg.SHA256) && m.needsConsent(cur, mf, v.trust) {
		return res, fmt.Errorf("plugin %s %s is installed with different content and this package needs new consent; give it a new version", mf.ID, mf.Version)
	}
	if _, err := m.d.Store.Install(v.pkg, mf.Version); err != nil {
		return res, err
	}
	pending := false
	if !known {
		rec := plugin.Installed{ID: mf.ID, Version: mf.Version, Trust: v.trust, Manifest: mf, State: plugin.StateInstalled,
			Source: v.source, PackageSHA256: v.pkg.SHA256, InstalledAt: m.now(), UpdatedAt: m.now()}
		if err := m.d.Store.Save(rec); err != nil {
			return res, err
		}
		m.audit(req.Actor, req.Via, "plugin.install", rec.ID, rec.Version, string(v.trust)+" "+v.source)
		m.resolveBindingsLocked(req.Actor, req.Via)
	} else {
		pending, err = m.swapLocked(req, cur, v, &res)
		if err != nil {
			return res, err
		}
	}
	if req.Consent == nil {
		return res, nil
	}
	er := plugin.EnableRequest{ID: mf.ID, Actor: req.Actor, Via: req.Via, Accepted: req.Consent.Permissions,
		AcknowledgedRisk: req.Consent.Unverified, Pending: pending, ConsentDigest: req.Consent.Digest, Targets: manifest.TargetsOf(req.Consent.Scope)}
	if req.Consent.Actor != "" {
		er.Actor = req.Consent.Actor
	}
	if req.Consent.Via != "" {
		er.Via = req.Consent.Via
	}
	er.TypedID = req.TypedID
	if strings.HasPrefix(er.Via, "fleet:") {
		er.TypedID = mf.ID
	}
	if err := m.enableLocked(er); err != nil {
		return res, err
	}
	res.Enabled = true
	return res, nil
}

func (m *Manager) swapLocked(req plugin.InstallRequest, cur plugin.Installed, v *verified, res *plugin.InstallResult) (pending bool, err error) {
	mf := v.pkg.Manifest
	res.Updated = true
	newPerms, newPlaces := PlanUpdate(cur, mf)
	if m.needsConsent(cur, mf, v.trust) {
		d := m.capDelta(cur, mf, v.trust)
		cur.Pending = &plugin.PendingUpdate{Version: mf.Version, Manifest: mf, PackageSHA256: v.pkg.SHA256, Trust: v.trust, NewPermissions: newPerms,
			NewPlacements: newPlaces, NewRequires: d.newRequires, NewProvides: d.newProvides, RemovedProvides: d.removed, Affected: d.affected, Rebind: d.rebind}
		if err := m.d.Store.Save(cur); err != nil {
			return false, err
		}
		res.NewPermissions, res.NewPlacements = newPerms, newPlaces
		res.Updated, res.Pending = false, true
		m.audit(req.Actor, req.Via, "plugin.update", cur.ID, mf.Version, "pending consent")
		return true, nil
	}
	wasEnabled := cur.State == plugin.StateEnabled
	old := cur.Version
	if wasEnabled {
		m.stopLocked(cur.ID)
	}
	consented := cur.ConsentedPlacements()
	cur.Version, cur.Manifest, cur.Trust, cur.Source = mf.Version, mf, v.trust, v.source
	cur.PackageSHA256, cur.UpdatedAt, cur.Pending = v.pkg.SHA256, m.now(), nil
	cur.Granted = slices.DeleteFunc(slices.Clone(cur.Granted), func(p manifest.Permission) bool { return !slices.Contains(mf.Permissions, p) })
	cur.GrantedScope = keepTargets(grantedScope(cur.Granted, mf), cur.GrantedScope, cur.Granted)
	next := manifest.EffectivePlacements(mf)
	cur.GrantedPlacements = slices.DeleteFunc(slices.Clone(consented), func(l string) bool { return !slices.Contains(next, l) })
	if !wasEnabled {
		cur.State, cur.Reason, cur.Granted, cur.GrantedScope, cur.GrantedPlacements = plugin.StateInstalled, "", nil, manifest.Scope{}, nil
	}
	if wasEnabled {
		if err := m.startLocked(&cur); err != nil {
			cur.Version, cur.Manifest = old, m.restoreManifest(cur.ID, old, cur.Manifest)
			m.d.Log.Warnf("plugins: update %s: start failed: %v", cur.ID, err)
			return false, fmt.Errorf("plugin %s: start after update: %w", cur.ID, err)
		}
	}
	if err := m.d.Store.Save(cur); err != nil {
		return false, err
	}
	_ = m.d.Store.PruneVersions(cur.ID, cur.Version)
	m.resolveBindingsLocked(req.Actor, req.Via)
	m.audit(req.Actor, req.Via, "plugin.update", cur.ID, mf.Version, "from "+old)
	res.Enabled = wasEnabled
	return false, nil
}

// keepTargets copies the admin-picked targets of old onto the permissions in granted.
func keepTargets(next, old manifest.Scope, granted []manifest.Permission) manifest.Scope {
	keep := map[manifest.Permission][]string{}
	for p, ts := range manifest.TargetsOf(old) {
		if slices.Contains(granted, p) {
			keep[p] = ts
		}
	}
	return next.WithTargets(keep)
}

// needsConsent reports whether replacing enabled cur with mf at trust must wait for consent.
func needsConsent(cur plugin.Installed, mf manifest.Manifest, trust plugin.Trust) bool {
	downgrade := cur.Trust == plugin.TrustVerified && trust != plugin.TrustVerified
	perms, places := PlanUpdate(cur, mf)
	return cur.State == plugin.StateEnabled && (len(perms) > 0 || len(places) > 0 || downgrade)
}

// needsConsent adds the capability changes an update makes to the package-level rule.
func (m *Manager) needsConsent(cur plugin.Installed, mf manifest.Manifest, trust plugin.Trust) bool {
	if needsConsent(cur, mf, trust) {
		return true
	}
	if cur.State == plugin.StateRevoked || cur.State == plugin.StateIncompatible {
		return false
	}
	d := m.capDelta(cur, mf, trust)
	if len(d.affected) > 0 || len(d.rebind) > 0 {
		return true
	}
	return cur.State == plugin.StateEnabled && (len(d.newRequires) > 0 || len(d.newProvides) > 0)
}

func (m *Manager) restoreManifest(id, version string, fallback manifest.Manifest) manifest.Manifest {
	b, err := m.d.Store.ReadFile(id, version, "plugin.json", manifest.MaxManifestBytes)
	if err != nil {
		return fallback
	}
	if mf, err := manifest.Decode(b); err == nil {
		return mf
	}
	return fallback
}

// Enable implements plugin.Lifecycle.
func (m *Manager) Enable(req plugin.EnableRequest) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.enableLocked(req)
}

func (m *Manager) enableLocked(req plugin.EnableRequest) error {
	if _, dev := m.devSession(req.ID); dev {
		return fmt.Errorf("plugin %s is attached in dev mode", req.ID)
	}
	rec, err := m.d.Store.Load(req.ID)
	if err != nil {
		return err
	}
	switch rec.State {
	case plugin.StateRevoked:
		return fmt.Errorf("%w: %s", protocol.ErrRevoked, rec.Reason)
	case plugin.StateIncompatible:
		return fmt.Errorf("%w: %s", protocol.ErrIncompatible, rec.Reason)
	}
	pushedUpdate := strings.HasPrefix(req.Via, "fleet:") && rec.State == plugin.StateEnabled
	if pushedUpdate {
		req.Targets = nil
	}
	consent, err := CheckEnable(rec, req, m.d.Policy(), m.now())
	if err != nil {
		return err
	}
	if rec.State == plugin.StateEnabled || rec.State == plugin.StateFailed {
		consent.Scope = keepTargets(consent.Scope, rec.GrantedScope, consent.Permissions)
		if !pushedUpdate {
			consent.Scope = consent.Scope.WithTargets(req.Targets)
		}
	}
	old := rec.Version
	next := rec
	if req.Pending {
		p := rec.Pending
		next.Version, next.Manifest, next.Trust, next.PackageSHA256 = p.Version, p.Manifest, p.Trust, p.PackageSHA256
		next.Pending = nil
	}
	if err := protocol.HostAPICompatible(next.Manifest.HostAPI); err != nil {
		return err
	}
	if r := m.reg(); r != nil {
		if reason, revoked := r.Revocation(next.ID, next.Version); revoked {
			return fmt.Errorf("%w: %s", protocol.ErrRevoked, reason)
		}
	}
	if len(next.Manifest.Requires) > 0 {
		if err := m.checkEnableRequires(next, req.Pending); err != nil {
			return err
		}
	}
	next.Granted, next.GrantedScope, next.GrantedPlacements = consent.Permissions, consent.Scope, manifest.EffectivePlacements(next.Manifest)
	next.Consents = append(append([]plugin.ConsentRecord(nil), rec.Consents...), consent)
	next.State, next.Reason, next.UpdatedAt = plugin.StateEnabled, "", m.now()
	m.stopLocked(next.ID)
	if err := m.startLocked(&next); err != nil {
		return err
	}
	if err := m.d.Store.Save(next); err != nil {
		m.stopLocked(next.ID)
		return err
	}
	m.audit(req.Actor, req.Via, "plugin.consent", next.ID, next.Version, permList(consent.Permissions))
	m.audit(req.Actor, req.Via, "plugin.enable", next.ID, next.Version, "")
	m.resolveBindingsLocked(req.Actor, req.Via)
	if req.Pending && old != next.Version {
		_ = m.d.Store.PruneVersions(next.ID, next.Version)
		m.audit(req.Actor, req.Via, "plugin.update", next.ID, next.Version, "from "+old)
	}
	return nil
}

// SetTargets implements plugin.Lifecycle.
func (m *Manager) SetTargets(req plugin.SetTargetsRequest) error {
	if strings.HasPrefix(req.Via, "fleet:") {
		return fmt.Errorf("%w: targets are set on the host, not pushed", protocol.ErrPermissionDenied)
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	rec, err := m.d.Store.Load(req.ID)
	if err != nil {
		return err
	}
	if len(req.Targets) == 0 {
		return nil
	}
	if err := manifest.CheckTargets(rec.Granted, req.Targets); err != nil {
		return fmt.Errorf("%s: %w", req.ID, err)
	}
	perms := slices.Sorted(maps.Keys(req.Targets))
	detail := make([]string, len(perms))
	for i, p := range perms {
		detail[i] = string(p) + "=" + strings.Join(req.Targets[p], ",")
	}
	next := rec.GrantedScope.WithTargets(req.Targets)
	if reflect.DeepEqual(next, rec.GrantedScope) {
		return nil
	}
	rec.GrantedScope, rec.UpdatedAt = next, m.now()
	if err := m.d.Store.Save(rec); err != nil {
		return err
	}
	m.audit(req.Actor, req.Via, "plugin.scope", rec.ID, rec.Version, strings.Join(detail, ";"))
	if _, started := m.token(rec.ID); !started || rec.State != plugin.StateEnabled {
		return nil
	}
	m.stopLocked(rec.ID)
	if err := m.startLocked(&rec); err != nil {
		reason := "start: " + err.Error()
		if errors.Is(err, ErrHostPolicy) {
			reason = PolicyReasonPrefix + err.Error()
		}
		m.setStateLocked(rec, plugin.StateFailed, reason, "plugin.failed")
		return &plugin.ScopeRestartError{ID: rec.ID, Err: err}
	}
	m.audit(req.Actor, req.Via, "plugin.restart", rec.ID, rec.Version, "scope changed")
	return nil
}

func permList(ps []manifest.Permission) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = string(p)
	}
	return strings.Join(s, ",")
}

// Disable implements plugin.Lifecycle.
func (m *Manager) Disable(id, actor, via string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.disableLocked(id, actor, via, ""); err != nil {
		return err
	}
	m.resolveBindingsLocked(actor, via)
	return nil
}

func (m *Manager) disableLocked(id, actor, via, detail string) error {
	rec, err := m.d.Store.Load(id)
	if err != nil {
		return err
	}
	m.stopLocked(id)
	if h := m.host(); h != nil {
		h.ResolveAll(id, "plugin disabled")
	}
	if rec.State == plugin.StateEnabled || rec.State == plugin.StateFailed {
		rec.State, rec.Reason = plugin.StateInstalled, ""
	}
	rec.Granted, rec.GrantedScope, rec.GrantedPlacements, rec.UpdatedAt = nil, manifest.Scope{}, nil, m.now()
	if err := m.d.Store.Save(rec); err != nil {
		return err
	}
	m.audit(actor, via, "plugin.disable", id, rec.Version, detail)
	return nil
}

// Remove implements plugin.Lifecycle.
func (m *Manager) Remove(id, actor, via string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	_, err := m.removeLocked(id, actor, via, false)
	return err
}

// Update implements plugin.Lifecycle.
func (m *Manager) Update(req plugin.UpdateRequest) ([]plugin.UpdateResult, error) {
	r := m.reg()
	if r == nil {
		return nil, protocol.ErrUnavailable
	}
	var recs []plugin.Installed
	if req.ID != "" {
		rec, err := m.d.Store.Load(req.ID)
		if err != nil {
			return nil, err
		}
		recs = []plugin.Installed{rec}
	} else {
		all, err := m.d.Store.List()
		if err != nil {
			return nil, err
		}
		recs = all
	}
	var out []plugin.UpdateResult
	for _, rec := range recs {
		if rec.Source != "registry" {
			if req.ID != "" {
				out = append(out, plugin.UpdateResult{ID: rec.ID, From: rec.Version, To: rec.Version, Error: "not installed from the registry"})
			}
			continue
		}
		latest, ok := r.Latest(rec.ID)
		cmp := 0
		if ok {
			cmp = cmpVersion(latest, rec.Version)
		}
		if !ok || cmp <= 0 {
			if req.ID != "" {
				out = append(out, plugin.UpdateResult{ID: rec.ID, From: rec.Version, To: rec.Version})
			}
			continue
		}
		ur := plugin.UpdateResult{ID: rec.ID, From: rec.Version, To: latest}
		ir, err := m.Install(plugin.InstallRequest{Ref: rec.ID + "@" + latest, Actor: req.Actor, Via: req.Via, RequireVerified: true})
		if err != nil {
			ur.Error = err.Error()
		} else if !ir.Updated {
			ur.NeedsConsent, ur.NeedsPlacements, ur.Pending = ir.NewPermissions, ir.NewPlacements, ir.Pending
		} else {
			ur.NeedsEnable = !ir.Enabled
		}
		out = append(out, ur)
	}
	return out, nil
}

func cmpVersion(a, b string) int {
	va, ea := update.ParseVersion(a)
	vb, eb := update.ParseVersion(b)
	if ea != nil || eb != nil {
		return 0
	}
	return update.CompareVersions(va, vb)
}

func (m *Manager) withDefaults(s *manifest.ConfigSchema, v map[string]json.RawMessage) map[string]json.RawMessage {
	if m.d.WithDefaults == nil {
		return v
	}
	if r := m.d.WithDefaults(s, v); r != nil {
		return r
	}
	return v
}

// SetConfig implements plugin.Lifecycle.
func (m *Manager) SetConfig(req plugin.SetConfigRequest) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	rec, err := m.d.Store.Load(req.ID)
	if err != nil {
		return err
	}
	schema := rec.Manifest.ConfigSchema
	if schema == nil {
		return fmt.Errorf("plugin %s has no settings", req.ID)
	}
	in := make(map[string]string, len(req.Values))
	for k, v := range req.Values {
		if p := schema.Properties[k]; p != nil && p.Format == manifest.FormatSecret && v == "" {
			continue
		}
		in[k] = v
	}
	var typed map[string]json.RawMessage
	if m.d.Coerce != nil {
		var ferrs manifest.FieldErrors
		typed, ferrs = m.d.Coerce(schema, in)
		if len(ferrs) > 0 {
			return ferrs
		}
	}
	old, err := m.d.Store.ReadConfig(req.ID)
	if err != nil {
		return err
	}
	merged := make(map[string]json.RawMessage, len(old.Values)+len(typed))
	for k, v := range old.Values {
		merged[k] = v
	}
	for k, v := range typed {
		merged[k] = v
	}
	for _, k := range req.Unset {
		delete(merged, k)
	}
	if m.d.Validate != nil {
		if ferrs := m.d.Validate(schema, m.withDefaults(schema, merged)); len(ferrs) > 0 {
			return ferrs
		}
	}
	h := m.host()
	if running, _ := m.running(req.ID); running && h != nil {
		ferrs, err := h.ValidateConfig(req.ID, m.withDefaults(schema, merged))
		if err != nil && !errors.Is(err, protocol.ErrUnavailable) && !errors.Is(err, protocol.ErrNotRunning) {
			return err
		}
		if len(ferrs) > 0 {
			return ferrs
		}
	}
	if err := m.d.Store.WriteConfig(req.ID, protocol.ConfigResponse{Values: merged}); err != nil {
		return err
	}
	if h != nil {
		if cfg, err := m.ConfigValues(req.ID); err == nil {
			h.NotifyConfig(req.ID, cfg)
		}
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	detail := "set: " + strings.Join(keys, ",")
	if len(req.Unset) > 0 {
		un := append([]string(nil), req.Unset...)
		sort.Strings(un)
		detail += "; unset: " + strings.Join(un, ",")
	}
	m.audit(req.Actor, req.Via, "plugin.config", req.ID, rec.Version, detail)
	return nil
}

func (m *Manager) running(id string) (bool, int) {
	if m.d.Supervisor == nil {
		return false, 0
	}
	return m.d.Supervisor.Running(id)
}

// Config implements plugin.Lifecycle.
func (m *Manager) Config(id string) (plugin.RedactedConfig, error) {
	rec, ok := m.installed(id)
	if !ok {
		return plugin.RedactedConfig{}, protocol.ErrNotFound
	}
	cfg, err := m.d.Store.ReadConfig(id)
	if err != nil {
		return plugin.RedactedConfig{}, err
	}
	schema := rec.Manifest.ConfigSchema
	vals := m.withDefaults(schema, cfg.Values)
	var secrets []string
	if m.d.Redact != nil && schema != nil {
		if v, s := m.d.Redact(schema, vals); v != nil {
			vals, secrets = v, s
		}
	}
	if vals == nil {
		vals = map[string]json.RawMessage{}
	}
	return plugin.RedactedConfig{Schema: schema, Values: vals, SecretsSet: secrets, Revision: cfg.Revision}, nil
}

// File implements plugin.Lifecycle.
func (m *Manager) File(id, name string) (manifest.FileDecl, []byte, error) {
	rec, ok := m.installed(id)
	if !ok {
		return manifest.FileDecl{}, nil, protocol.ErrNotFound
	}
	for _, f := range rec.Manifest.Contributes.Files {
		if f.Name != name {
			continue
		}
		b, err := m.d.Store.ReadFile(id, rec.Version, "files/"+name, maxFileBytes)
		if err != nil {
			return manifest.FileDecl{}, nil, err
		}
		return f, b, nil
	}
	return manifest.FileDecl{}, nil, protocol.ErrNotFound
}

// PackageFile implements plugin.Lifecycle.
func (m *Manager) PackageFile(id string) (plugin.PackageInfo, error) {
	rec, err := m.d.Store.Load(id)
	if err != nil {
		return plugin.PackageInfo{}, err
	}
	p := filepath.Join(m.d.Store.VersionDir(id, rec.Version), ArchiveName)
	st, err := os.Stat(p)
	if err != nil {
		return plugin.PackageInfo{}, protocol.ErrNotFound
	}
	return plugin.PackageInfo{ID: id, Version: rec.Version, Path: p, SHA256: rec.PackageSHA256, Size: st.Size(), Trust: rec.Trust}, nil
}

// List implements plugin.Lifecycle.
func (m *Manager) List() ([]plugin.Status, error) {
	recs, err := m.d.Store.List()
	if err != nil {
		return nil, err
	}
	m.rmu.RLock()
	for _, s := range m.dev {
		recs = append(recs, s.rec)
	}
	m.rmu.RUnlock()
	sort.Slice(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
	all, _ := m.records(nil)
	out := make([]plugin.Status, len(recs))
	for i, rec := range recs {
		out[i] = m.status(rec, &all)
	}
	return out, nil
}

// Get implements plugin.Lifecycle.
func (m *Manager) Get(id string) (plugin.Status, error) {
	rec, ok := m.installed(id)
	if !ok {
		return plugin.Status{}, protocol.ErrNotFound
	}
	return m.status(rec, nil), nil
}

func (m *Manager) status(rec plugin.Installed, recs *records) plugin.Status {
	st := plugin.Status{Installed: rec}
	m.capStatus(rec, &st, recs)
	st.Running, st.Restarts = m.running(rec.ID)
	if m.d.Isolation != nil {
		st.Isolation = m.d.Isolation()
	}
	if m.d.Unisolated != nil {
		st.Unisolated = m.d.Unisolated()
	}
	if h := m.host(); h != nil {
		st.Health = h.Health(rec.ID)
	}
	if r := m.reg(); r != nil {
		if latest, ok := r.Latest(rec.ID); ok && cmpVersion(latest, rec.Version) > 0 {
			st.UpdateAvailable = latest
		}
		if reason, revoked := r.Revocation(rec.ID, rec.Version); revoked {
			st.RevokedReason = reason
		}
	}
	if rec.State == plugin.StateRevoked && st.RevokedReason == "" {
		st.RevokedReason = rec.Reason
	}
	return st
}

// installed returns the record for id, dev sessions included.
func (m *Manager) installed(id string) (plugin.Installed, bool) {
	if s, ok := m.devSession(id); ok {
		return s.rec, true
	}
	rec, err := m.d.Store.Load(id)
	return rec, err == nil
}

// Enabled lists enabled plugins, dev sessions included.
func (m *Manager) Enabled() []plugin.Installed {
	recs, _ := m.d.Store.List()
	out := recs[:0]
	for _, r := range recs {
		if r.State == plugin.StateEnabled {
			out = append(out, r)
		}
	}
	m.rmu.RLock()
	for _, s := range m.dev {
		out = append(out, s.rec)
	}
	m.rmu.RUnlock()
	return out
}

// ConfigValues returns stored values with schema defaults, secrets included.
func (m *Manager) ConfigValues(id string) (protocol.ConfigResponse, error) {
	rec, ok := m.installed(id)
	if !ok {
		return protocol.ConfigResponse{}, protocol.ErrNotFound
	}
	cfg, err := m.d.Store.ReadConfig(id)
	if err != nil {
		return protocol.ConfigResponse{}, err
	}
	cfg.Values = m.withDefaults(rec.Manifest.ConfigSchema, cfg.Values)
	if cfg.Values == nil {
		cfg.Values = map[string]json.RawMessage{}
	}
	return cfg, nil
}
