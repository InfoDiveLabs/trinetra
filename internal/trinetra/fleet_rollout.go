package trinetra

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

const (
	rolloutReportGrace = 30 * time.Second
	rolloutOfferTTL    = 5 * time.Minute
	rolloutCacheWait   = 30 * time.Minute
	rolloutSelfID      = "master"
	rolloutCacheKeep   = 2
	rolloutCheckWait   = 10 * time.Minute
)

type rolloutCache interface {
	EnsureCached(ctx context.Context, src update.Source, version string, arches []string) (update.Manifest, error)
	Has(version string, arches []string) bool
	Manifest(version string) (update.Manifest, error)
	Prune(keep int, inUse string) error
	StorePointer(channel string, pointer, sig []byte) (update.Pointer, error)
}

type rolloutDeps struct {
	store      *rolloutStore
	cache      func() (rolloutCache, error)
	nodes      func() []fleet.Node
	link       func(id string) string
	push       func(id string, f fleet.Frame) bool
	audit      func(actor, action, target, detail string, now int64)
	selfReport func() *fleet.UpdateReport
	selfName   func() string
	applySelf  func(version, origin string) error
	// submit raises the rollout incident, notify sends an info message, recoverIncident
	// resolves the rollout incident and every child alert folded into it.
	submit          func(Alert)
	notify          func(Alert)
	recoverIncident func(rolloutID, title string, now time.Time)
	source          func() update.Source
	keys            update.KeySet
	checkEvery      func() time.Duration
	now             func() time.Time
	log             errlog.Logger
	async           func(func())
	start           time.Time
}

// rolloutEngine carries out the rollout state machine: it feeds node reports into
// rollout.Step, persists the result and only then performs the requested side effects.
type rolloutEngine struct {
	d  rolloutDeps
	mu sync.Mutex

	releases fleet.ReleaseStore

	rmu       sync.Mutex
	reports   map[string]*rollout.NodeReport
	contactAt map[string]time.Time

	caching   atomic.Bool
	checking  atomic.Bool
	lastCheck atomic.Int64
	recovered bool
}

func newRolloutEngine(d rolloutDeps) *rolloutEngine {
	if d.async == nil {
		d.async = func(f func()) { safego.Once("rollout:async", func(context.Context) { f() }) }
	}
	if d.now == nil {
		d.now = time.Now
	}
	return &rolloutEngine{d: d, reports: map[string]*rollout.NodeReport{}, contactAt: map[string]time.Time{}}
}

func toNodeReport(u *fleet.UpdateReport) *rollout.NodeReport {
	if u == nil {
		return nil
	}
	r := &rollout.NodeReport{Arch: u.Arch, Channel: u.Channel, Accept: u.Accept, Running: u.Running, Floor: u.Floor, Binaries: u.Binaries, Bad: u.Bad}
	if p := u.Pending; p != nil {
		r.Pending = &rollout.PendingReport{Version: p.Version, Phase: p.Phase, Origin: p.Origin}
	}
	if l := u.Last; l != nil {
		r.Last = &rollout.ResultReport{Version: l.Version, From: l.From, Outcome: l.Outcome, Detail: l.Detail, At: l.At, Origin: l.Origin}
	}
	if o := u.Offer; o != nil {
		r.Offer = &rollout.OfferReport{RolloutID: o.RolloutID, Version: o.Version, State: o.State, Class: rollout.ErrorClass(o.Class), Error: o.Error, At: o.At}
	}
	return r
}

// Observe records a node's live report; a contact without an update report (an older
// child) keeps whatever was known before.
func (e *rolloutEngine) Observe(id string, now time.Time, u *fleet.LiveUpdate) {
	if e == nil || u == nil {
		return
	}
	e.rmu.Lock()
	defer e.rmu.Unlock()
	e.contactAt[id] = now
	if u.Update != nil {
		e.reports[id] = toNodeReport(u.Update)
	}
}

func (e *rolloutEngine) reportOf(id string) *rollout.NodeReport {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	return e.reports[id]
}

func (e *rolloutEngine) ready(now time.Time, nodes []fleet.Node) bool {
	if now.Sub(e.d.start) >= rolloutReportGrace {
		return true
	}
	e.rmu.Lock()
	defer e.rmu.Unlock()
	for _, n := range nodes {
		if n.Self || n.Revoked {
			continue
		}
		if l := e.d.link(n.ID); l != rollout.LinkOnline && l != rollout.LinkLagging {
			continue
		}
		if at, ok := e.contactAt[n.ID]; !ok || at.Before(e.d.start) {
			return false
		}
	}
	return true
}

func (e *rolloutEngine) inputs(st rolloutState) rollout.Inputs {
	in := rollout.Inputs{Holds: st.Holds, Pin: st.Pin}
	for _, n := range e.d.nodes() {
		if n.Self {
			continue
		}
		in.Nodes = append(in.Nodes, rollout.NodeInput{ID: n.ID, Name: n.Name, Tags: n.Tags, Link: e.d.link(n.ID), Report: e.reportOf(n.ID), Revoked: n.Revoked})
	}
	self := rollout.NodeInput{ID: rolloutSelfID, Name: e.d.selfName(), Self: true, Link: rollout.LinkOnline}
	if u := e.d.selfReport(); u != nil {
		self.Report = toNodeReport(u)
	}
	in.Nodes = append(in.Nodes, self)
	if a := st.Active; a != nil {
		in.Release = rollout.ReleaseInfo{Version: a.Version, Channel: a.Channel}
		if c, err := e.d.cache(); err != nil {
			e.d.log.Warnf("rollout: release cache: %v", err)
		} else if c.Has(a.Version, rolloutArches(in.Nodes)) {
			in.Cached = true
			if m, err := c.Manifest(a.Version); err == nil {
				in.Release.MinUpgradeFrom = m.MinUpgradeFrom
			}
		}
	}
	return in
}

func rolloutArches(nodes []rollout.NodeInput) []string {
	seen := map[string]bool{runtime.GOARCH: true}
	for _, n := range nodes {
		if n.Report != nil && n.Report.Arch != "" && !n.Revoked {
			seen[n.Report.Arch] = true
		}
	}
	out := make([]string, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func newRolloutID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (e *rolloutEngine) usable() (rolloutState, error) {
	if err := e.d.store.Inert(); err != nil {
		return rolloutState{}, err
	}
	return e.d.store.Snapshot(), nil
}

// Tick advances the active rollout one step.
func (e *rolloutEngine) Tick(now time.Time) {
	if e == nil {
		return
	}
	e.maybeCheck(now)
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.usable()
	if err != nil || st.Settings.Mode == rollout.ModeOff || st.Active == nil || st.Active.Phase.Terminal() {
		return
	}
	if !e.ready(now, e.d.nodes()) {
		return
	}
	if !e.recovered {
		e.recovered = true
		e.recoverSelf(st.Active, now)
	}
	next, acts := rollout.Step(*st.Active, e.inputs(st), st.Settings, now)
	if !reflect.DeepEqual(next, *st.Active) {
		if err := e.d.store.Mutate(func(s *rolloutState) error { s.Active = &next; return nil }); err != nil {
			e.d.log.Errorf("rollout: persist: %v", err)
			return
		}
	}
	e.execute(acts, "rollout", next, now)
}

// recoverSelf re-runs the master's own apply when a crash fell between persisting the
// stage and starting the apply: nothing is pending, no new result exists and the master
// still runs the old build.
func (e *rolloutEngine) recoverSelf(a *rollout.Rollout, now time.Time) {
	if a.Self == nil || a.Self.State != rollout.NodeApplying {
		return
	}
	u := toNodeReport(e.d.selfReport())
	if u == nil || u.Pending != nil || u.Running == a.Version {
		return
	}
	if l := u.Last; l != nil && l.Version == a.Version && l.At > a.Self.BaseAt {
		return
	}
	e.applySelf(*a, now)
}

func (e *rolloutEngine) applySelf(a rollout.Rollout, now time.Time) {
	err := e.d.applySelf(a.Version, "fleet:"+a.ID)
	if err == nil {
		return
	}
	e.d.log.Errorf("rollout: master apply: %v", err)
	if !errors.Is(err, errUpdateAlreadyRunning) && !errors.Is(err, errUpdateInProgress) {
		e.d.audit("rollout", rollout.EventFailed, a.ID, "master apply: "+err.Error(), now.Unix())
		return
	}
	_ = e.d.store.Mutate(func(s *rolloutState) error {
		if s.Active != nil && s.Active.ID == a.ID && s.Active.Self != nil && s.Active.Self.State == rollout.NodeApplying {
			s.Active.Self.State, s.Active.Self.StartedAt = rollout.NodePending, 0
		}
		return nil
	})
}

func (e *rolloutEngine) execute(acts []rollout.Action, actor string, r rollout.Rollout, now time.Time) {
	for _, a := range acts {
		switch a.Kind {
		case rollout.ActOffer:
			e.pushOffer(a.NodeID, r, now)
		case rollout.ActCancel:
			b, _ := json.Marshal(fleet.UpdateCancelData{RolloutID: a.RolloutID})
			e.d.push(a.NodeID, fleet.Frame{Type: fleet.FrameUpdateCancel, Data: b})
		case rollout.ActApplySelf:
			e.applySelf(r, now)
		case rollout.ActEnsureCache:
			e.ensureCached(r, now)
		case rollout.ActAlert:
			e.raise(a, r, now)
		case rollout.ActRecover:
			e.recoverAlert(a, now)
		case rollout.ActNotify:
			if e.d.notify != nil {
				e.d.notify(Alert{Key: rolloutIncidentKey(a.RolloutID) + ":" + a.Event, Title: a.Detail, Severity: SevInfo, Kind: "fire", Source: "fleet", Time: now.Unix()})
			}
		case rollout.ActAudit:
			target := a.NodeID
			if target == "" {
				target = a.RolloutID
			}
			detail := fmt.Sprintf("rollout %s v%s", a.RolloutID, a.Version)
			if a.Detail != "" {
				detail += ": " + a.Detail
			}
			e.d.audit(actor, a.Event, target, detail, now.Unix())
		}
	}
}

func (e *rolloutEngine) pushOffer(id string, r rollout.Rollout, now time.Time) {
	b, _ := json.Marshal(fleet.UpdateOfferData{RolloutID: r.ID, Version: r.Version, Expires: now.Add(rolloutOfferTTL).Unix()})
	e.d.push(id, fleet.Frame{Type: fleet.FrameUpdateOffer, Data: b})
}

func (e *rolloutEngine) ensureCached(r rollout.Rollout, now time.Time) {
	if !e.caching.CompareAndSwap(false, true) {
		return
	}
	arches := rolloutArches(e.inputs(rolloutState{}).Nodes)
	e.d.async(func() {
		defer e.caching.Store(false)
		c, err := e.d.cache()
		if err == nil {
			src := e.d.source()
			if src == nil {
				err = errors.New("update.source is none; import a bundle")
			} else {
				ctx, cancel := context.WithTimeout(context.Background(), rolloutCacheWait)
				defer cancel()
				_, err = c.EnsureCached(ctx, src, r.Version, arches)
			}
		}
		if err != nil {
			e.d.log.Warnf("rollout: cache %s: %v", r.Version, err)
			e.d.audit("rollout", "fleet.release.cache_failed", r.Version, err.Error(), e.d.now().Unix())
			return
		}
		e.d.audit("rollout", "fleet.release.cached", r.Version, fmt.Sprint(arches), e.d.now().Unix())
	})
}

// OnConnect re-pushes an offer a node has not acknowledged yet.
func (e *rolloutEngine) OnConnect(id string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.usable()
	if err != nil || st.Active == nil || st.Active.Paused || st.Active.Phase.Terminal() {
		return
	}
	if rec := st.Active.Nodes[id]; rec != nil && rec.State == rollout.NodeOffered {
		e.pushOffer(id, *st.Active, e.d.now())
	}
}

// Create starts a rollout of version; an active catchup rollout is superseded.
func (e *rolloutEngine) Create(version, channel, actor string, auto bool) (rollout.Rollout, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.usable()
	if err != nil {
		return rollout.Rollout{}, err
	}
	if st.Settings.Mode == rollout.ModeOff {
		return rollout.Rollout{}, errors.New("fleet rollouts are off (mode=off)")
	}
	v, err := update.ParseVersion(version)
	if err != nil {
		return rollout.Rollout{}, err
	}
	if st.Pin != "" {
		if p, err := update.ParseVersion(st.Pin); err == nil && update.CompareVersions(v, p) > 0 {
			return rollout.Rollout{}, fmt.Errorf("version %s is above the pin %s", v, st.Pin)
		}
	}
	now := e.d.now()
	var acts []rollout.Action
	var old rollout.Rollout
	superseded := false
	if a := st.Active; a != nil && !a.Phase.Terminal() {
		if a.Phase != rollout.PhaseCatchup || a.Paused {
			return rollout.Rollout{}, fmt.Errorf("rollout %s to %s is still active", a.ID, a.Version)
		}
		old, acts = rollout.Supersede(*a, v.String(), now)
		superseded = true
	}
	id, err := newRolloutID()
	if err != nil {
		return rollout.Rollout{}, err
	}
	r := rollout.Rollout{ID: id, Version: v.String(), Channel: channel, Auto: auto, CreatedBy: actor, CreatedAt: now.Unix(), Phase: rollout.PhaseWaiting}
	if err := e.d.store.Mutate(func(s *rolloutState) error {
		if superseded {
			s.Active = &old
			s.archiveActive(now.Unix())
		}
		s.Active = &r
		return nil
	}); err != nil {
		return rollout.Rollout{}, err
	}
	if superseded {
		e.execute(acts, actor, old, now)
	}
	mode := "manual"
	if auto {
		mode = "auto"
	}
	e.d.audit(actor, rollout.EventCreate, r.ID, fmt.Sprintf("v%s %s (%s)", r.Version, r.Channel, mode), now.Unix())
	return r, nil
}

func (e *rolloutEngine) operate(actor string, fn func(rollout.Rollout, time.Time) (rollout.Rollout, []rollout.Action, error)) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.usable()
	if err != nil {
		return err
	}
	if st.Active == nil {
		return errors.New("no active rollout")
	}
	now := e.d.now()
	next, acts, err := fn(*st.Active, now)
	if err != nil {
		return err
	}
	if err := e.d.store.Mutate(func(s *rolloutState) error {
		s.Active = &next
		s.archiveActive(now.Unix())
		return nil
	}); err != nil {
		return err
	}
	e.execute(acts, actor, next, now)
	return nil
}

// Pause stops new offers.
func (e *rolloutEngine) Pause(reason, actor string) error {
	return e.operate(actor, func(r rollout.Rollout, now time.Time) (rollout.Rollout, []rollout.Action, error) {
		n, a := rollout.Pause(r, reason, actor, now)
		return n, a, nil
	})
}

// Resume clears a pause.
func (e *rolloutEngine) Resume(actor string) error {
	return e.operate(actor, func(r rollout.Rollout, now time.Time) (rollout.Rollout, []rollout.Action, error) {
		n, a, err := rollout.Resume(r, actor, now)
		var blocked *rollout.ResumeBlockedError
		if errors.As(err, &blocked) {
			err = errors.New(blocked.Message(e.nodeName))
		}
		return n, a, err
	})
}

// Abort ends the active rollout.
func (e *rolloutEngine) Abort(actor string) error {
	return e.operate(actor, func(r rollout.Rollout, now time.Time) (rollout.Rollout, []rollout.Action, error) {
		n, a := rollout.Abort(r, actor, now)
		return n, a, nil
	})
}

// Retry puts a failed node back in line.
func (e *rolloutEngine) Retry(nodeID, actor string) error {
	return e.operate(actor, func(r rollout.Rollout, now time.Time) (rollout.Rollout, []rollout.Action, error) {
		return rollout.Retry(r, nodeID, now)
	})
}

// newMasterRolloutEngine wires the engine to the master's registry, tracker, hub and audit
// log. Nothing is created on disk until a rollout needs it.
func newMasterRolloutEngine(d fleetDeps, dir string, reg *fleet.Registry, tracker *fleet.Tracker, hub *fleet.Hub, audit *auditLog, selfName func() string, submit func(Alert), recoverIncident func(string, string, time.Time)) *rolloutEngine {
	rlog := errlog.For("rollout")
	store := openRolloutStore(filepath.Join(dir, "rollout.json"))
	if err := store.Inert(); err != nil {
		rlog.Errorf("fleet: %v; rollouts are disabled until it is fixed or removed", err)
	}
	slot := d.updates
	if slot == nil {
		slot = &updateSlot{}
	}
	var (
		cacheMu sync.Mutex
		cache   *releaseCache
	)
	openCache := func() (*releaseCache, error) {
		cacheMu.Lock()
		defer cacheMu.Unlock()
		if cache == nil {
			c, err := OpenReleaseCache(filepath.Join(dir, "releases"), update.ProductionKeys())
			if err != nil {
				return nil, err
			}
			cache = c
		}
		return cache, nil
	}
	getCache := func() (rolloutCache, error) { return openCache() }
	eng := newRolloutEngine(rolloutDeps{
		store: store,
		cache: getCache,
		nodes: reg.List,
		link:  func(id string) string { return string(tracker.State(id)) },
		push:  hub.Push,
		audit: func(actor, action, target, detail string, now int64) {
			if err := audit.Append(actor, action, target, detail, now); err != nil {
				rlog.Errorf("fleet: audit: %v", err)
			}
		},
		selfReport:      newUpdateReporter(d.getCfg).Report,
		selfName:        selfName,
		submit:          submit,
		notify:          d.alert,
		recoverIncident: recoverIncident,
		keys:            update.ProductionKeys(),
		checkEvery:      func() time.Duration { return d.getCfg().UpdateCheckInterval() },
		applySelf: func(version, origin string) error {
			c := d.getCfg()
			rc, err := getCache()
			if err != nil {
				return err
			}
			cc, ok := rc.(*releaseCache)
			if !ok {
				return errors.New("rollout: release cache unavailable")
			}
			u := newUpdater(c)
			u.src, u.actor = cc.Source(version), origin
			return startSelfApply(slot, u, c, applyOptions{Version: version, Origin: origin}, rlog)
		},
		source: func() update.Source { return updateSource(d.getCfg()) },
		now:    time.Now,
		log:    rlog,
		start:  time.Now(),
	})
	eng.releases = lazyReleaseStore{open: openCache}
	return eng
}

func startSelfApply(slot *updateSlot, u updater, c *config.Config, opts applyOptions, log errlog.Logger) error {
	done, err := slot.begin()
	if err != nil {
		return err
	}
	if err := u.preflightApply(c, opts); err != nil {
		slot.abort()
		return err
	}
	safego.Once("rollout:apply", func(context.Context) {
		err := releasing(done, func() error {
			_, err := u.apply(context.Background(), c, opts)
			return err
		})
		if err != nil {
			log.Errorf("fleet: master rollout apply: %v", err)
		}
	})
	return nil
}

// ReleaseStore is what the master serves cached releases to children from.
func (e *rolloutEngine) ReleaseStore() fleet.ReleaseStore { return e.releases }

// Mode is the configured rollout mode.
func (e *rolloutEngine) Mode() string {
	if e == nil {
		return rollout.ModeOff
	}
	return e.d.store.Snapshot().Settings.Mode
}

func (e *rolloutEngine) channelsInUse() []string {
	seen := map[string]bool{}
	add := func(r *rollout.NodeReport) {
		if r != nil && (r.Channel == "stable" || r.Channel == "beta") {
			seen[r.Channel] = true
		}
	}
	for _, n := range e.d.nodes() {
		if !n.Self && !n.Revoked {
			add(e.reportOf(n.ID))
		}
	}
	add(toNodeReport(e.d.selfReport()))
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func (e *rolloutEngine) maybeCheck(now time.Time) {
	st, err := e.usable()
	if err != nil || st.Settings.Mode == rollout.ModeOff || !e.ready(now, e.d.nodes()) {
		return
	}
	last := e.lastCheck.Load()
	for _, c := range st.Channels {
		last = max(last, c.CheckedAt)
	}
	if last != 0 && now.Sub(time.Unix(last, 0)) < e.d.checkEvery() {
		return
	}
	if !e.checking.CompareAndSwap(false, true) {
		return
	}
	e.lastCheck.Store(now.Unix())
	e.d.async(func() {
		defer e.checking.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), rolloutCheckWait)
		defer cancel()
		if err := e.runCheck(ctx, "rollout"); err != nil {
			e.d.log.Warnf("rollout: check: %v", err)
		}
	})
}

// Check fetches the channel pointers now and caches the releases they name.
func (e *rolloutEngine) Check(ctx context.Context, actor string) error {
	st, err := e.usable()
	if err != nil {
		return err
	}
	if st.Settings.Mode == rollout.ModeOff {
		return errors.New("fleet rollouts are off (mode=off)")
	}
	if !e.checking.CompareAndSwap(false, true) {
		return errors.New("a release check is already running")
	}
	defer e.checking.Store(false)
	return e.runCheck(ctx, actor)
}

func (e *rolloutEngine) runCheck(ctx context.Context, actor string) error {
	now := e.d.now()
	st := e.d.store.Snapshot()
	cache, cerr := e.d.cache()
	src := e.d.source()
	arches := rolloutArches(e.inputs(rolloutState{}).Nodes)
	recs := map[string]ChannelRecord{}
	for _, ch := range e.channelsInUse() {
		rec := st.Channels[ch]
		rec.CheckedAt, rec.Error = now.Unix(), ""
		switch {
		case src == nil:
			rec.Error = "update.source is none; import a bundle"
		default:
			ptr, praw, psig, err := update.FetchLatestRaw(ctx, src, e.d.keys, ch, now)
			if err != nil {
				rec.Error = err.Error()
				break
			}
			rec.Version = ptr.Version
			if t, err := time.Parse(time.RFC3339, ptr.Issued); err == nil {
				rec.Issued = t.Unix()
			}
			if cerr != nil {
				rec.Error = "cache: " + cerr.Error()
				break
			}
			had := cache.Has(ptr.Version, arches)
			if _, err := cache.EnsureCached(ctx, src, ptr.Version, arches); err != nil {
				rec.Error = "cache: " + err.Error()
				break
			}
			if !had {
				e.d.audit(actor, "fleet.release.cached", ptr.Version, fmt.Sprint(arches), now.Unix())
			}
			if _, err := cache.StorePointer(ch, praw, psig); err != nil {
				rec.Error = "relay pointer: " + err.Error()
			}
		}
		recs[ch] = rec
	}
	if err := e.d.store.Mutate(func(s *rolloutState) error {
		if s.Channels == nil {
			s.Channels = map[string]ChannelRecord{}
		}
		for ch, rec := range recs {
			s.Channels[ch] = rec
		}
		return nil
	}); err != nil {
		return err
	}
	if cerr == nil {
		inUse := ""
		if a := e.d.store.Snapshot().Active; a != nil {
			inUse = a.Version
		}
		if err := cache.Prune(rolloutCacheKeep, inUse); err != nil {
			e.d.log.Warnf("rollout: prune release cache: %v", err)
		}
	}
	e.maybeAuto()
	return nil
}

func (e *rolloutEngine) maybeAuto() {
	st := e.d.store.Snapshot()
	pointers := map[string]string{}
	for ch, rec := range st.Channels {
		if rec.Error == "" && rec.Version != "" {
			pointers[ch] = rec.Version
		}
	}
	aborted := map[string]bool{}
	seen := map[string]bool{}
	for _, h := range st.History {
		if !seen[h.Version] {
			seen[h.Version] = true
			aborted[h.Version] = h.Outcome == rollout.PhaseAborted
		}
	}
	choice, _ := rollout.Decide(st.Settings.Mode, pointers, st.Active, e.inputs(st).Nodes, st.Pin, aborted)
	if choice == nil {
		return
	}
	if _, err := e.Create(choice.Version, choice.Channel, "auto", true); err != nil {
		e.d.log.Errorf("rollout: auto rollout to %s: %v", choice.Version, err)
	}
}

// ImportRelease verifies a signed bundle directory and caches it for rollouts.
func (e *rolloutEngine) ImportRelease(ctx context.Context, dir, actor string) (string, error) {
	st, err := e.usable()
	if err != nil {
		return "", err
	}
	if st.Settings.Mode == rollout.ModeOff {
		return "", errors.New("fleet rollouts are off (mode=off)")
	}
	src := update.DirSource{Dir: dir}
	m, _, err := update.FetchRelease(ctx, src, e.d.keys, "")
	if err != nil {
		return "", err
	}
	c, err := e.d.cache()
	if err != nil {
		return "", err
	}
	arches := rolloutArches(e.inputs(rolloutState{}).Nodes)
	if _, err := c.EnsureCached(ctx, src, m.Version, arches); err != nil {
		return "", err
	}
	e.d.audit(actor, "fleet.release.import", m.Version, fmt.Sprint(arches), e.d.now().Unix())
	return m.Version, nil
}

const rolloutFoldPrefix = "covered by fleet rollout "

func rolloutIncidentKey(id string) string { return "fleet:rollout:" + id }

func rolloutFoldReason(id string) string { return rolloutFoldPrefix + id + " incident" }

func (e *rolloutEngine) nodeName(id string) string {
	if id == rolloutSelfID {
		return e.d.selfName()
	}
	for _, n := range e.d.nodes() {
		if n.ID == id {
			return n.Name
		}
	}
	return id
}

func (e *rolloutEngine) failureBody(r rollout.Rollout) string {
	var lines []string
	if s := r.Self; s != nil && s.State == rollout.NodeFailed {
		lines = append(lines, e.nodeName(rolloutSelfID)+": "+s.Reason)
	}
	ids := make([]string, 0, len(r.Nodes))
	for id, rec := range r.Nodes {
		if rec.State == rollout.NodeFailed {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		lines = append(lines, e.nodeName(id)+": "+r.Nodes[id].Reason)
	}
	return strings.Join(lines, "\n")
}

func (e *rolloutEngine) raise(a rollout.Action, r rollout.Rollout, now time.Time) {
	if e.d.submit == nil {
		return
	}
	title := fmt.Sprintf("fleet rollout to %s: %s", r.Version, a.Detail)
	if a.Event == "paused" {
		title = fmt.Sprintf("fleet rollout to %s paused: %s", r.Version, a.Detail)
	}
	e.d.submit(Alert{Key: rolloutIncidentKey(r.ID), Title: title, Body: e.failureBody(r), Severity: SevCritical, Kind: "fire", Source: "fleet", Time: now.Unix()})
}

func (e *rolloutEngine) recoverAlert(a rollout.Action, now time.Time) {
	if e.d.recoverIncident == nil {
		return
	}
	verb := "resumed"
	switch a.Event {
	case rollout.EventAbort:
		verb = "aborted"
	case rollout.EventSuper:
		verb = "superseded"
	}
	e.d.recoverIncident(a.RolloutID, fmt.Sprintf("fleet rollout to %s %s", a.Version, verb), now)
}

func (e *rolloutEngine) active() *rollout.Rollout {
	if e == nil || e.d.store.Inert() != nil {
		return nil
	}
	if a := e.d.store.Snapshot().Active; a != nil && !a.Phase.Terminal() {
		return a
	}
	return nil
}

// pausedForFailure reports whether rollout id is active and paused by a failure.
func (e *rolloutEngine) pausedForFailure(id string) bool {
	a := e.active()
	return a != nil && a.ID == id && a.Paused && a.PauseReason == rollout.PauseFailure
}

func isUpdateFailureAlert(a Alert) bool {
	return a.Kind != "recover" && (a.Key == "update:restore_failed" || a.Key == "update:result" && a.Severity == SevCritical)
}

// foldReason reports the rollout whose incident covers a child's own update-failure alert.
func (e *rolloutEngine) foldReason(nodeID string, a Alert) (string, bool) {
	r := e.active()
	if r == nil || !isUpdateFailureAlert(a) || !r.Paused || r.PauseReason != rollout.PauseFailure {
		return "", false
	}
	switch rec := r.Nodes[nodeID]; {
	case rec == nil:
		return "", false
	case rec.State == rollout.NodeOffered, rec.State == rollout.NodeApplying, rec.State == rollout.NodeSoaking, rec.State == rollout.NodeFailed:
		return r.ID, true
	}
	return "", false
}

// coversOwnAlert reports whether the master's own update-failure alert is already
// covered by the rollout incident for its failed master stage.
func (e *rolloutEngine) coversOwnAlert(a Alert) bool {
	r := e.active()
	return r != nil && isUpdateFailureAlert(a) && r.Paused && r.PauseReason == rollout.PauseFailure && r.Self != nil && r.Self.State == rollout.NodeFailed
}

// expectsRestart reports whether a node is mid-update and expected to drop off while its
// daemon restarts, so its going quiet is not a node-down page yet.
func (e *rolloutEngine) expectsRestart(id string, now time.Time) bool {
	if e == nil {
		return false
	}
	st, err := e.usable()
	if err != nil || st.Active == nil || st.Active.Phase.Terminal() {
		return false
	}
	rec := st.Active.Nodes[id]
	if rec == nil || (rec.State != rollout.NodeOffered && rec.State != rollout.NodeApplying) || rec.OfferedAt == 0 {
		return false
	}
	return now.Unix()-rec.OfferedAt <= int64(st.Settings.NodeTimeout.D()/time.Second)
}

// SetSettings validates and stores the fleet rollout settings.
func (e *rolloutEngine) SetSettings(s rollout.Settings, actor string) error {
	if err := s.Validate(e2eRolloutLimits()); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.usable(); err != nil {
		return err
	}
	if err := e.d.store.Mutate(func(st *rolloutState) error { st.Settings = s; return nil }); err != nil {
		return err
	}
	e.d.audit(actor, "fleet.rollout.settings", "settings", fmt.Sprintf("mode=%s batch=%s soak=%s canary_soak=%s node_timeout=%s max_failures=%d include_master=%t",
		s.Mode, s.BatchSize, s.Soak.D(), s.CanarySoak.D(), s.NodeTimeout.D(), s.MaxFailures, s.IncludeMaster), e.d.now().Unix())
	return nil
}
