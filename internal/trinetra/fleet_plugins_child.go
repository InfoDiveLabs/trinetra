package trinetra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

const (
	phaseOffered     = "offered"
	phaseDownloading = "downloading"
	phaseInstalled   = "installed"
	phaseEnabled     = "enabled"
	phaseFailed      = "failed"
	phaseRemoved     = "removed"
)

type pluginChild struct {
	lifecycle       func() plugin.Lifecycle
	registry        func() plugin.Registry
	allowUnverified func() bool
	acceptControl   func() bool
	masterID        string
	dir             string
	log             errlog.Logger

	opMu sync.Mutex
	wg   sync.WaitGroup

	mu       sync.Mutex
	reports  map[string]fleet.PluginReport
	inflight map[string]inflightDownload
	depCalls map[string]*depCall
}

type inflightDownload struct {
	id     string
	cancel context.CancelFunc
}

func newManagedPluginApplier(lifecycle func() plugin.Lifecycle, via string) ManagedPluginApplier {
	return func(id string, values, last map[string]string) (bool, error) {
		lc := lifecycle()
		if lc == nil {
			return false, protocol.ErrUnavailable
		}
		cur, err := lc.Config(id)
		if errors.Is(err, protocol.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		have := configStrings(cur.Values)
		need := map[string]string{}
		for k, v := range values {
			if slices.Contains(cur.SecretsSet, k) {
				if last[k] != v {
					need[k] = v
				}
			} else if have[k] != v {
				need[k] = v
			}
		}
		if len(need) == 0 {
			return true, nil
		}
		if err := lc.SetConfig(plugin.SetConfigRequest{ID: id, Values: need, Actor: "fleet", Via: via}); err != nil {
			return false, err
		}
		return true, nil
	}
}

var activePluginChild atomic.Pointer[pluginChild]

func handleChildPluginFrame(fetch chunkFetcher, f fleet.Frame) {
	if !strings.HasPrefix(f.Type, "plugin_") {
		return
	}
	if c := activePluginChild.Load(); c != nil {
		c.HandleFrame(f, fetch)
	}
}

func childPluginReports() []fleet.PluginReport {
	if c := activePluginChild.Load(); c != nil {
		return c.Reports()
	}
	return nil
}

func newPluginChild(lifecycle func() plugin.Lifecycle, registry func() plugin.Registry, allowUnverified, acceptControl func() bool, masterID, dir string, log errlog.Logger) *pluginChild {
	return &pluginChild{lifecycle: lifecycle, registry: registry, allowUnverified: allowUnverified, acceptControl: acceptControl, masterID: masterID, dir: dir, log: log,
		reports: map[string]fleet.PluginReport{}, inflight: map[string]inflightDownload{}, depCalls: map[string]*depCall{}}
}

func (c *pluginChild) via() string { return "fleet:" + c.masterID }

func (c *pluginChild) report(r fleet.PluginReport) {
	c.mu.Lock()
	c.reports[r.ID] = r
	c.mu.Unlock()
}

// Reports returns the per-plugin push progress, sorted by plugin id.
func (c *pluginChild) Reports() []fleet.PluginReport {
	c.mu.Lock()
	out := make([]fleet.PluginReport, 0, len(c.reports))
	for _, r := range c.reports {
		out = append(out, r)
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// HandleFrame processes a plugin_* frame from the master; slow work runs in goroutines so the stream read loop never blocks.
func (c *pluginChild) HandleFrame(f fleet.Frame, fetch chunkFetcher) {
	switch f.Type {
	case fleet.FramePluginOffer:
		var o fleet.PluginOffer
		if json.Unmarshal(f.Data, &o) == nil {
			c.handleOffer(o, fetch)
		}
	case fleet.FramePluginRemove:
		var r fleet.PluginRemove
		if json.Unmarshal(f.Data, &r) == nil {
			c.handleRemove(r)
		}
	case fleet.FramePluginRevoke:
		var r fleet.PluginRevoke
		if json.Unmarshal(f.Data, &r) == nil {
			c.handleRevoke(r)
		}
	}
}

func (c *pluginChild) handleOffer(o fleet.PluginOffer, fetch chunkFetcher) {
	rep := fleet.PluginReport{ID: o.ID, Version: o.Version, Phase: phaseOffered, Size: o.Size}
	switch o.Trust {
	case plugin.TrustVerified:
	case plugin.TrustUnverified:
		if c.allowUnverified == nil || !c.allowUnverified() {
			rep.Phase, rep.Error = phaseFailed, "unverified plugins are disabled on this node"
			c.report(rep)
			return
		}
	default:
		rep.Phase, rep.Error = phaseFailed, "unsupported trust level for a pushed plugin"
		c.report(rep)
		return
	}
	if manifest.MaxTier(o.Consent.Permissions) >= manifest.TierHigh && (c.acceptControl == nil || !c.acceptControl()) {
		rep.Phase, rep.Error = phaseFailed, pluginrt.PushedControlMsg
		c.report(rep)
		return
	}
	sha := strings.ToLower(o.SHA256)
	if !sha256Pattern.MatchString(sha) {
		rep.Phase, rep.Error = phaseFailed, "invalid package digest"
		c.report(rep)
		return
	}
	if lc := c.lifecycle(); lc != nil {
		if st, err := lc.Get(o.ID); err == nil && st.PackageSHA256 == sha {
			rep.Phase, rep.State = phaseInstalled, st.State
			if st.State == plugin.StateEnabled {
				rep.Phase = phaseEnabled
			}
			c.report(rep)
			return
		}
	}
	c.mu.Lock()
	if _, busy := c.inflight[sha]; busy {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.inflight[sha] = inflightDownload{id: o.ID, cancel: cancel}
	c.reports[o.ID] = rep
	c.mu.Unlock()

	c.wg.Add(1)
	safego.Once("fleet:plugin:install", func(context.Context) {
		defer c.wg.Done()
		defer func() {
			cancel()
			c.mu.Lock()
			delete(c.inflight, sha)
			c.mu.Unlock()
		}()
		c.install(ctx, o, sha, fetch)
	})
}

func (c *pluginChild) install(ctx context.Context, o fleet.PluginOffer, sha string, fetch chunkFetcher) {
	left, err := c.installDeps(ctx, o.Deps, fetch, 1)
	if err == nil {
		_, err = c.installShared(ctx, o, sha, fetch)
		if err == nil {
			return
		}
	} else {
		c.report(fleet.PluginReport{ID: o.ID, Version: o.Version, Phase: phaseFailed, Size: o.Size, Error: err.Error()})
		c.log.Errorf("plugins: push of %s from %s failed: %v", o.ID, c.via(), err)
	}
	if len(left) > 0 {
		note := "; dependencies left installed: " + strings.Join(left, ", ")
		c.mu.Lock()
		r := c.reports[o.ID]
		r.Error += note
		c.reports[o.ID] = r
		c.mu.Unlock()
		c.log.Errorf("plugins: push of %s from %s failed after installing%s", o.ID, c.via(), note)
	}
}

// installDeps installs the providers of an offer before the offer itself, skipping any this node already has; it returns the ids it installed and fails on the first dependency that cannot be satisfied.
func (c *pluginChild) installDeps(ctx context.Context, deps []fleet.PluginOffer, fetch chunkFetcher, depth int) (installed []string, err error) {
	for _, d := range deps {
		if depth > capability.MaxResolveDepth {
			return installed, fmt.Errorf("dependency %s: requirements nest deeper than %d levels", d.ID, capability.MaxResolveDepth)
		}
		sha := strings.ToLower(d.SHA256)
		if d.Trust != plugin.TrustVerified || !manifest.IDPattern.MatchString(d.ID) || !sha256Pattern.MatchString(sha) {
			return installed, fmt.Errorf("dependency %s: not a verified package offer", d.ID)
		}
		sub, err := c.installDeps(ctx, d.Deps, fetch, depth+1)
		installed = append(installed, sub...)
		if err != nil {
			return installed, err
		}
		skip, by, err := c.decide(d, sha)
		if err != nil {
			return installed, fmt.Errorf("dependency %s: %w", d.ID, err)
		}
		if skip {
			c.noteSatisfied(d, by)
			continue
		}
		did, err := c.installShared(ctx, d, sha, fetch)
		var sat errDepSatisfied
		if errors.As(err, &sat) {
			continue
		}
		if err != nil {
			return installed, fmt.Errorf("dependency %s: %w", d.ID, err)
		}
		if did {
			installed = append(installed, d.ID)
		}
	}
	return installed, nil
}

// errDepSatisfied is returned by a dependency install that found another provider already serving the capability; offers waiting on the same package must install it themselves.
type errDepSatisfied struct{ by string }

func (e errDepSatisfied) Error() string { return "satisfied by " + e.by }

const phaseSatisfied = "satisfied"

// noteSatisfied records that dependency d needed no install because provider by serves it; a package already running under d's own id is not a note.
func (c *pluginChild) noteSatisfied(d fleet.PluginOffer, by string) {
	if by == d.ID {
		return
	}
	c.report(fleet.PluginReport{ID: d.ID, Version: d.Version, Phase: phaseSatisfied, Size: d.Size, Error: "satisfied by " + by})
}

type depCall struct {
	done chan struct{}
	err  error
}

// installShared installs package sha once however many offers, top-level or dependency, need it at the same time; did reports whether this call did the install. A waiter retries once when the install it waited on was cancelled by its own offer.
func (c *pluginChild) installShared(ctx context.Context, d fleet.PluginOffer, sha string, fetch chunkFetcher) (did bool, err error) {
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		call, busy := c.depCalls[sha]
		if !busy {
			call = &depCall{done: make(chan struct{})}
			c.depCalls[sha] = call
		}
		c.mu.Unlock()
		if !busy {
			call.err = c.installOne(ctx, d, sha, fetch)
			c.mu.Lock()
			delete(c.depCalls, sha)
			c.mu.Unlock()
			close(call.done)
			return call.err == nil, call.err
		}
		select {
		case <-call.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		var sat errDepSatisfied
		switch {
		case errors.As(call.err, &sat):
			if d.For == "" && attempt < 2 {
				continue
			}
			return false, call.err
		case errors.Is(call.err, context.Canceled) && ctx.Err() == nil && attempt == 0:
			continue
		}
		return false, call.err
	}
}

// decide says whether dependency d is already satisfied on this node (skip), may be installed, or cannot be: the node's own provider is never replaced by an older one or re-enabled.
func (c *pluginChild) decide(d fleet.PluginOffer, sha string) (skip bool, by string, err error) {
	lc := c.lifecycle()
	if lc == nil {
		return false, "", protocol.ErrUnavailable
	}
	ref, perr := manifest.ParseCapRef(d.For)
	if perr != nil {
		return false, "", perr
	}
	provides := func(st plugin.Status) bool {
		for _, ps := range st.Provides {
			if ps.Capability == ref.Key() && ps.Minor >= ref.Minor {
				return true
			}
		}
		return false
	}
	if st, err := lc.Get(d.ID); err == nil {
		if st.PackageSHA256 != sha && st.Trust != plugin.TrustVerified && st.Trust != plugin.TrustFirstParty {
			return false, "", fmt.Errorf("a different copy of %s is installed on this node", d.ID)
		}
		switch {
		case st.State != plugin.StateEnabled:
			return false, "", fmt.Errorf("provider %s is disabled on this node", d.ID)
		case st.PackageSHA256 == sha:
			return true, d.ID, nil
		case st.Trust == plugin.TrustVerified || st.Trust == plugin.TrustFirstParty:
			if provides(st) {
				return true, d.ID, nil
			}
			if cmpPluginVersion(d.Version, st.Version) <= 0 {
				return false, "", fmt.Errorf("provider %s %s on this node cannot serve %s and is not older than the offered %s", d.ID, st.Version, d.For, d.Version)
			}
		}
		return false, "", nil
	}
	list, err := lc.List()
	if err != nil {
		return false, "", err
	}
	for _, st := range list {
		if st.ID != d.ID && st.State == plugin.StateEnabled && (st.Trust == plugin.TrustVerified || st.Trust == plugin.TrustFirstParty) && provides(st) {
			return true, st.ID, nil
		}
	}
	return false, "", nil
}

func cmpPluginVersion(a, b string) int {
	va, ea := update.ParseVersion(a)
	vb, eb := update.ParseVersion(b)
	if ea != nil || eb != nil {
		return 0
	}
	return update.CompareVersions(va, vb)
}

func (c *pluginChild) installOne(ctx context.Context, o fleet.PluginOffer, sha string, fetch chunkFetcher) error {
	rep := fleet.PluginReport{ID: o.ID, Version: o.Version, Phase: phaseDownloading, Size: o.Size}
	fail := func(err error) {
		rep.Phase, rep.Error = phaseFailed, err.Error()
		c.report(rep)
		c.log.Errorf("plugins: push of %s from %s failed: %v", o.ID, c.via(), err)
	}
	c.report(rep)
	path, err := downloadPackage(ctx, fetch, c.dir, sha, o.Size, func(n int64) {
		rep.Received = n
		c.report(rep)
	})
	if err != nil {
		fail(err)
		return err
	}
	defer os.Remove(path)

	c.opMu.Lock()
	defer c.opMu.Unlock()
	if ctx.Err() != nil {
		fail(ctx.Err())
		return ctx.Err()
	}
	lc := c.lifecycle()
	if lc == nil {
		fail(protocol.ErrUnavailable)
		return protocol.ErrUnavailable
	}
	if o.For != "" {
		skip, by, err := c.decide(o, sha)
		if err != nil {
			fail(err)
			return err
		}
		if skip && by != o.ID {
			c.noteSatisfied(o, by)
			return errDepSatisfied{by}
		}
		if skip {
			rep.Phase, rep.Received = phaseEnabled, rep.Size
			c.report(rep)
			return nil
		}
	}
	consent := o.Consent
	consent.Via = c.via()
	res, err := lc.Install(plugin.InstallRequest{
		Ref: path, Actor: "fleet", Via: c.via(), ExpectSHA256: sha, Consent: &consent,
		RequireVerified: o.Trust == plugin.TrustVerified,
	})
	if err != nil {
		fail(err)
		return err
	}
	rep.Version, rep.Phase, rep.State = res.Version, phaseInstalled, plugin.StateInstalled
	if res.Enabled {
		rep.State = plugin.StateEnabled
	}
	c.report(rep)
	if len(o.Config) > 0 {
		if err := lc.SetConfig(plugin.SetConfigRequest{ID: o.ID, Values: o.Config, Actor: "fleet", Via: c.via()}); err != nil {
			fail(err)
			return err
		}
	}
	if !res.Enabled {
		err := lc.Enable(plugin.EnableRequest{ID: o.ID, Actor: "fleet", Via: c.via(), Accepted: consent.Permissions, AcknowledgedRisk: consent.Unverified, ConsentDigest: consent.Digest,
			Targets: manifest.TargetsOf(consent.Scope), TypedID: o.ID})
		if err != nil {
			fail(err)
			return err
		}
		rep.State = plugin.StateEnabled
	}
	rep.Phase = phaseEnabled
	rep.Received = rep.Size
	c.report(rep)
	return nil
}

func (c *pluginChild) handleRemove(r fleet.PluginRemove) {
	c.mu.Lock()
	for _, d := range c.inflight {
		if d.id == r.ID {
			d.cancel()
		}
	}
	c.mu.Unlock()
	c.wg.Add(1)
	safego.Once("fleet:plugin:remove", func(context.Context) {
		defer c.wg.Done()
		c.opMu.Lock()
		defer c.opMu.Unlock()
		rep := fleet.PluginReport{ID: r.ID, Phase: phaseRemoved}
		lc := c.lifecycle()
		if lc == nil {
			rep.Phase, rep.Error = phaseFailed, protocol.ErrUnavailable.Error()
		} else if err := lc.Remove(r.ID, "fleet", c.via()); err != nil && !errors.Is(err, protocol.ErrNotFound) {
			rep.Phase, rep.Error = phaseFailed, err.Error()
		}
		c.report(rep)
	})
}

func (c *pluginChild) handleRevoke(r fleet.PluginRevoke) {
	c.wg.Add(1)
	safego.Once("fleet:plugin:revoke", func(context.Context) {
		defer c.wg.Done()
		c.opMu.Lock()
		defer c.opMu.Unlock()
		lc := c.lifecycle()
		if lc == nil {
			return
		}
		list, err := lc.List()
		if err != nil {
			return
		}
		revoker, canRevoke := lc.(interface{ ApplyRevocations([]plugin.Revocation) })
		for _, rv := range r.Revocations {
			for _, st := range list {
				if !pluginrt.RevocationCovers(rv, st.ID, st.Version) {
					continue
				}
				if canRevoke {
					revoker.ApplyRevocations([]plugin.Revocation{rv})
				} else if err := lc.Disable(st.ID, "fleet", c.via()); err != nil {
					c.log.Errorf("plugins: revoke of %s %s from %s failed: %v", st.ID, st.Version, c.via(), err)
					continue
				}
				c.report(fleet.PluginReport{ID: st.ID, Version: st.Version, State: plugin.StateRevoked, Phase: phaseFailed, Error: "revoked: " + rv.Reason})
			}
		}
	})
}

type chunkFetcher func(ctx context.Context, sha string, off int64) ([]byte, int64, error)

// downloadPackage resumes <dir>/<sha>.part from its current size, verifies sha256 at the end, and returns the final path (<dir>/<sha>.tar.gz).
func downloadPackage(ctx context.Context, fetch chunkFetcher, dir, sha string, size int64, progress func(received int64)) (string, error) {
	sha = strings.ToLower(sha)
	if !sha256Pattern.MatchString(sha) {
		return "", errors.New("invalid package digest")
	}
	if size <= 0 || size > fleet.MaxPluginPackage {
		return "", fmt.Errorf("package size %d is outside the allowed range", size)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	part := filepath.Join(dir, sha+".part")
	final := filepath.Join(dir, sha+".tar.gz")
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fail := func(err error) (string, error) {
		f.Close()
		os.Remove(part)
		return "", err
	}
	off, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return "", err
	}
	if off > size {
		if err := f.Truncate(0); err != nil {
			return fail(err)
		}
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", err
	}
	if progress != nil {
		progress(off)
	}
	for off < size {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk, total, err := fetch(ctx, sha, off)
		if err != nil {
			return "", err
		}
		if total != size {
			return fail(fmt.Errorf("package size changed from %d to %d during transfer", size, total))
		}
		if len(chunk) == 0 {
			return "", errors.New("master ended the transfer early")
		}
		if off+int64(len(chunk)) > size {
			return fail(errors.New("package is larger than offered"))
		}
		if _, err := f.Write(chunk); err != nil {
			return "", err
		}
		off += int64(len(chunk))
		if progress != nil {
			progress(off)
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		return fail(errors.New("package digest mismatch"))
	}
	if err := os.Rename(part, final); err != nil {
		return "", err
	}
	return final, nil
}
