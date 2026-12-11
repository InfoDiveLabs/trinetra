package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

const updateReportProto = 1

// updateReporter builds the update posture a child sends on every live tick.
type updateReporter struct {
	cfg     func() *config.Config
	paths   updatePaths
	running func() string
	// offer returns the record of the last rollout offer, or nil.
	offer func() *fleet.OfferReport
}

func newUpdateReporter(cfg func() *config.Config) *updateReporter {
	return &updateReporter{cfg: cfg, paths: defaultUpdatePaths(), running: version.String}
}

// Report returns the child's current update posture; it never fails, a missing or
// unreadable state file just means no floor, pending update or result.
func (r *updateReporter) Report() *fleet.UpdateReport {
	c := r.cfg()
	rep := &fleet.UpdateReport{
		Proto:   updateReportProto,
		Arch:    runtime.GOARCH,
		Channel: c.UpdateChannel(),
		Accept:  c.UpdateFleetRollout() != "refuse",
		Running: strings.TrimPrefix(r.running(), "v"),
	}
	for _, name := range updateBinaries {
		if fi, err := os.Stat(filepath.Join(r.paths.BinDir, name)); err == nil && fi.Mode().IsRegular() {
			rep.Binaries = append(rep.Binaries, name)
		}
	}
	if st, err := update.LoadState(r.paths.dir()); err == nil {
		rep.Floor = st.Floor
		rep.Bad = st.Bad
		if p := st.Pending; p != nil {
			rep.Pending = &fleet.UpdatePendingReport{Version: p.Version, Phase: p.Phase, Origin: p.Origin}
		}
		if l := st.Last; l != nil {
			rep.Last = &fleet.UpdateResultReport{Version: l.Version, From: l.From, Outcome: l.Outcome, Detail: l.Detail, At: l.At, Origin: l.Origin}
		}
	}
	if r.offer != nil {
		rep.Offer = r.offer()
	}
	return rep
}

// agentRecord is fleet-child/rollout.json: the last offer this child handled.
type agentRecord struct {
	RolloutID  string `json:"rollout_id"`
	Version    string `json:"version"`
	ReceivedAt int64  `json:"received_at"`
	State      string `json:"state"`
	Class      string `json:"class,omitempty"`
	Error      string `json:"error,omitempty"`
	At         int64  `json:"at"`
}

type rolloutAgentDeps struct {
	path    string
	cfg     func() *config.Config
	slot    *updateSlot
	paths   updatePaths
	running func() string
	src     func() update.Source
	now     func() time.Time
	log     errlog.Logger
	apply   func(ctx context.Context, u updater, c *config.Config, opts applyOptions) error
}

// rolloutAgent handles the master's update offers on a child. Every install still goes
// through updater.apply, so signatures, policy and the health guard apply as for any update.
type rolloutAgent struct {
	d      rolloutAgentDeps
	mu     sync.Mutex
	rec    *agentRecord
	cancel context.CancelFunc
}

func newRolloutAgent(d rolloutAgentDeps) *rolloutAgent {
	if d.now == nil {
		d.now = time.Now
	}
	if d.apply == nil {
		d.apply = func(ctx context.Context, u updater, c *config.Config, opts applyOptions) error {
			_, err := u.apply(ctx, c, opts)
			return err
		}
	}
	a := &rolloutAgent{d: d}
	if b, err := os.ReadFile(d.path); err == nil {
		var r agentRecord
		if json.Unmarshal(b, &r) == nil && r.RolloutID != "" {
			a.rec = &r
			a.reconcile()
		}
	}
	return a
}

// reconcile settles an offer left "accepted" by a restart: a pending or finished swap
// is the guard's to decide; an apply that never reached the swap is retryable.
func (a *rolloutAgent) reconcile() {
	r := a.rec
	if r.State != "accepted" {
		return
	}
	st, err := update.LoadState(a.d.paths.dir())
	if err != nil {
		return
	}
	switch {
	case st.Pending != nil && st.Pending.Origin == "fleet:"+r.RolloutID:
	case st.Last != nil && st.Last.Origin == "fleet:"+r.RolloutID && st.Last.Version == r.Version:
		r.State = "done"
	case strings.TrimPrefix(a.d.running(), "v") == strings.TrimPrefix(r.Version, "v"):
		r.State = "done"
	default:
		r.State, r.Class, r.Error = "error", string(rollout.ClassTransport), "interrupted by a restart before the update started"
	}
	r.At = a.d.now().Unix()
	a.save()
}

func (a *rolloutAgent) save() {
	b, err := json.Marshal(a.rec)
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(a.d.path), 0o700); err == nil {
			err = writeFileAtomicSynced(a.d.path, b, 0o600)
		}
	}
	if err != nil {
		a.d.log.Errorf("fleet: save rollout offer record: %v", err)
	}
}

// Report returns the last offer's outcome for the live update, or nil if none was received.
func (a *rolloutAgent) Report() *fleet.OfferReport {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rec == nil {
		return nil
	}
	r := a.rec
	return &fleet.OfferReport{RolloutID: r.RolloutID, Version: r.Version, State: r.State, Class: r.Class, Error: r.Error, At: r.At}
}

// HandleFrame reacts to update_offer and update_cancel frames. It never blocks: the apply
// runs in its own goroutine.
func (a *rolloutAgent) HandleFrame(f fleet.Frame) {
	switch f.Type {
	case fleet.FrameUpdateOffer:
		var d fleet.UpdateOfferData
		if json.Unmarshal(f.Data, &d) == nil && d.RolloutID != "" {
			a.offer(d)
		}
	case fleet.FrameUpdateCancel:
		var d fleet.UpdateCancelData
		if json.Unmarshal(f.Data, &d) == nil {
			a.cancelOffer(d.RolloutID)
		}
	}
}

func (a *rolloutAgent) set(r agentRecord, state, class, msg string) {
	r.State, r.Class, r.Error, r.At = state, class, msg, a.d.now().Unix()
	a.rec = &r
	a.save()
}

func (a *rolloutAgent) offer(d fleet.UpdateOfferData) {
	now := a.d.now()
	if d.Expires > 0 && now.Unix() > d.Expires {
		return
	}
	v, err := update.ParseVersion(d.Version)
	if err != nil {
		return
	}
	rec := agentRecord{RolloutID: d.RolloutID, Version: v.String(), ReceivedAt: now.Unix()}
	c := a.d.cfg()

	a.mu.Lock()
	defer a.mu.Unlock()
	if cur := a.rec; cur != nil && cur.RolloutID == rec.RolloutID && cur.Version == rec.Version && (cur.State == "accepted" || cur.State == "done" && !a.rolledBackSince(cur)) {
		return
	}
	switch {
	case c.UpdateFleetRollout() == "refuse":
		a.set(rec, "declined", string(rollout.ClassPolicy), "update.fleet_rollout=refuse")
		return
	case c.UpdateChannel() == "off":
		a.set(rec, "declined", string(rollout.ClassPolicy), "update.channel=off")
		return
	}
	if st, err := update.LoadState(a.d.paths.dir()); err == nil && st.Pending != nil {
		a.set(rec, "error", string(rollout.ClassBusy), errUpdateInProgress.Error())
		return
	}
	done, err := a.d.slot.begin()
	if err != nil {
		a.set(rec, "error", string(rollout.ClassBusy), err.Error())
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.set(rec, "accepted", "", "")
	safego.Once("rollout:agent", func(context.Context) { a.run(ctx, cancel, done, rec, c) })
}

// rolledBackSince reports whether the guard rolled back the update an offer led to, after the
// offer arrived, so the same offer may be applied again.
func (a *rolloutAgent) rolledBackSince(cur *agentRecord) bool {
	st, err := update.LoadState(a.d.paths.dir())
	if err != nil || st.Last == nil {
		return false
	}
	l := st.Last
	return l.Outcome == "rolled_back" && l.Origin == "fleet:"+cur.RolloutID && l.At >= cur.ReceivedAt
}

func (a *rolloutAgent) updaterFor(c *config.Config, rolloutID string) updater {
	u := newUpdater(c)
	u.src, u.actor = a.d.src(), "fleet:"+rolloutID
	return u
}

func (a *rolloutAgent) run(ctx context.Context, cancel context.CancelFunc, done func(error), rec agentRecord, c *config.Config) {
	defer cancel()
	err := errUpdatePanicked
	defer func() { a.finish(rec, err) }()
	err = releasing(done, func() error {
		return a.d.apply(ctx, a.updaterFor(c, rec.RolloutID), c, applyOptions{Version: rec.Version, Origin: "fleet:" + rec.RolloutID})
	})
}

func (a *rolloutAgent) finish(rec agentRecord, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur := a.rec; cur == nil || cur.RolloutID != rec.RolloutID || cur.State != "accepted" {
		return
	}
	if err == nil {
		a.set(rec, "done", "", "")
		return
	}
	class := classifyApplyError(err)
	if class == rollout.ClassCancelled {
		a.d.log.Infof("fleet: rollout %s update to %s: %v", rec.RolloutID, rec.Version, err)
		a.set(rec, "cancelled", string(class), err.Error())
		return
	}
	a.d.log.Errorf("fleet: rollout %s update to %s: %v", rec.RolloutID, rec.Version, err)
	a.set(rec, "error", string(class), err.Error())
}

func (a *rolloutAgent) cancelOffer(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rec == nil || a.rec.RolloutID != id || a.rec.State != "accepted" || a.cancel == nil {
		return
	}
	if st, err := update.LoadState(a.d.paths.dir()); err != nil || st.Pending != nil {
		return
	}
	a.cancel()
	a.set(*a.rec, "cancelled", string(rollout.ClassCancelled), "cancelled by the master")
}

// classifyApplyError maps an updater.apply error to the class reported to the master.
func classifyApplyError(err error) rollout.ErrorClass {
	var smoke smokeFailure
	var netErr net.Error
	var urlErr *url.Error
	switch {
	case errors.Is(err, errUpdateInProgress), errors.Is(err, errUpdateAlreadyRunning):
		return rollout.ClassBusy
	case errors.Is(err, update.ErrAlreadyInstalled), errors.Is(err, update.ErrDowngrade), errors.Is(err, update.ErrTooOld),
		errors.Is(err, update.ErrWrongChannel), errors.Is(err, errKnownBad):
		return rollout.ClassPolicy
	case errors.Is(err, update.ErrBadSignature), errors.Is(err, update.ErrMalformed), errors.Is(err, update.ErrMissingSignature),
		errors.Is(err, update.ErrWrongProduct), errors.Is(err, update.ErrNoKeys), errors.Is(err, update.ErrExpired):
		return rollout.ClassVerify
	case errors.As(err, &smoke):
		return rollout.ClassSmoke
	case errors.Is(err, context.Canceled):
		return rollout.ClassCancelled
	case errors.Is(err, update.ErrNotFound), errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr), errors.As(err, &urlErr):
		return rollout.ClassTransport
	}
	return rollout.ClassLocal
}
