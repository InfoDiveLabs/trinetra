package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

type agentFixture struct {
	t     *testing.T
	a     *rolloutAgent
	cfg   *config.Config
	slot  *updateSlot
	paths updatePaths
	path  string
	now   time.Time

	mu      sync.Mutex
	applied []applyOptions
	srcs    []update.Source
	gate    chan struct{}
	started chan struct{}
	result  error
	onApply func(ctx context.Context)
}

func newAgentFixture(t *testing.T) *agentFixture {
	t.Helper()
	f := &agentFixture{t: t, cfg: config.Default(), slot: &updateSlot{}, paths: testUpdatePaths(t), now: time.Unix(1_800_000_000, 0),
		started: make(chan struct{}, 8)}
	f.path = filepath.Join(t.TempDir(), "fleet-child", "rollout.json")
	f.a = f.build()
	return f
}

func (f *agentFixture) build() *rolloutAgent {
	return newRolloutAgent(rolloutAgentDeps{
		path:    f.path,
		cfg:     func() *config.Config { return f.cfg },
		slot:    f.slot,
		paths:   f.paths,
		running: func() string { return "0.5.0" },
		src:     func() update.Source { return update.DirSource{Dir: "unused"} },
		now:     func() time.Time { return f.now },
		log:     funcLog(f.t.Logf),
		apply: func(ctx context.Context, u updater, c *config.Config, opts applyOptions) error {
			f.mu.Lock()
			f.applied = append(f.applied, opts)
			f.srcs = append(f.srcs, u.src)
			gate, onApply, res := f.gate, f.onApply, f.result
			f.mu.Unlock()
			if rec := readAgentRecord(f.t, f.path); rec == nil || rec.State != "accepted" {
				f.t.Errorf("record not persisted as accepted before the apply ran: %+v", rec)
			}
			if onApply != nil {
				onApply(ctx)
			}
			f.started <- struct{}{}
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return res
		},
	})
}

func readAgentRecord(t *testing.T, path string) *agentRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var r agentRecord
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func (f *agentFixture) offer(id, version string, expires int64) {
	b, _ := json.Marshal(fleet.UpdateOfferData{RolloutID: id, Version: version, Expires: expires})
	f.a.HandleFrame(fleet.Frame{Type: fleet.FrameUpdateOffer, Data: b})
}

func (f *agentFixture) cancel(id string) {
	b, _ := json.Marshal(fleet.UpdateCancelData{RolloutID: id})
	f.a.HandleFrame(fleet.Frame{Type: fleet.FrameUpdateCancel, Data: b})
}

func (f *agentFixture) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied)
}

func (f *agentFixture) waitStarted() {
	f.t.Helper()
	select {
	case <-f.started:
	case <-time.After(5 * time.Second):
		f.t.Fatal("apply did not start")
	}
}

func (f *agentFixture) waitState(want string) *fleet.OfferReport {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r := f.a.Report(); r != nil && r.State == want {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("state never became %s: %+v", want, f.a.Report())
	return nil
}

func (f *agentFixture) future() int64 { return f.now.Add(5 * time.Minute).Unix() }

func TestRolloutAgentRefuseDeclines(t *testing.T) {
	f := newAgentFixture(t)
	f.cfg.Update.FleetRollout = "refuse"
	f.offer("r1", "0.5.1", f.future())
	r := f.a.Report()
	if r == nil || r.State != "declined" || r.Class != "policy" || r.RolloutID != "r1" || r.Version != "0.5.1" {
		t.Fatalf("report = %+v", r)
	}
	if f.applyCount() != 0 {
		t.Fatal("applied despite refuse")
	}
}

func TestRolloutAgentChannelOffDeclines(t *testing.T) {
	f := newAgentFixture(t)
	f.cfg.Update.Channel = "off"
	f.offer("r1", "0.5.1", f.future())
	if r := f.a.Report(); r == nil || r.State != "declined" {
		t.Fatalf("report = %+v", r)
	}
	if f.applyCount() != 0 {
		t.Fatal("applied with channel off")
	}
}

func TestRolloutAgentExpiredOfferIgnored(t *testing.T) {
	f := newAgentFixture(t)
	f.offer("r1", "0.5.1", f.now.Add(-time.Second).Unix())
	if f.a.Report() != nil || f.applyCount() != 0 {
		t.Fatalf("expired offer acted on: %+v", f.a.Report())
	}
	if _, err := os.Stat(f.path); err == nil {
		t.Fatal("an ignored offer wrote a record")
	}
}

func TestRolloutAgentBadVersionIgnored(t *testing.T) {
	f := newAgentFixture(t)
	f.offer("r1", "not-a-version", f.future())
	if f.applyCount() != 0 {
		t.Fatal("applied a malformed version")
	}
}

func TestRolloutAgentAcceptsPersistsThenApplies(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.mu.Lock()
	o := f.applied[0]
	src := f.srcs[0]
	f.mu.Unlock()
	if o.Version != "0.5.1" || o.Origin != "fleet:r1" || o.Force || o.Bundle != "" {
		t.Fatalf("apply options = %+v", o)
	}
	if src == nil {
		t.Fatal("apply ran without the fleet source")
	}
	if r := f.a.Report(); r.State != "accepted" {
		t.Fatalf("report = %+v", r)
	}
	close(f.gate)
	if r := f.waitState("done"); r.Class != "" {
		t.Fatalf("report = %+v", r)
	}
	if busy, _ := f.slot.progress(); busy {
		t.Fatal("slot still held after the apply returned")
	}
}

func TestRolloutAgentDuplicateOfferAppliesOnce(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.offer("r1", "0.5.1", f.future())
	close(f.gate)
	f.waitState("done")
	f.offer("r1", "0.5.1", f.future())
	time.Sleep(50 * time.Millisecond)
	if f.applyCount() != 1 {
		t.Fatalf("applies = %d", f.applyCount())
	}
	if r := f.a.Report(); r.State != "done" {
		t.Fatalf("report = %+v", r)
	}
}

func (f *agentFixture) rolledBack(rolloutID string, at time.Time) {
	f.t.Helper()
	st, _ := update.LoadState(f.paths.dir())
	st.Last = &update.Result{Version: "0.5.1", From: "0.5.0", Outcome: "rolled_back", Origin: "fleet:" + rolloutID, At: at.Unix()}
	if err := update.SaveState(f.paths.dir(), st); err != nil {
		f.t.Fatal(err)
	}
}

func TestRolloutAgentReofferAfterRollbackAppliesAgain(t *testing.T) {
	f := newAgentFixture(t)
	f.offer("r1", "0.5.1", f.future())
	f.waitState("done")
	f.now = f.now.Add(10 * time.Second)
	f.rolledBack("r1", f.now)
	f.now = f.now.Add(10 * time.Second)
	f.offer("r1", "0.5.1", f.future())
	f.waitState("done")
	if f.applyCount() != 2 {
		t.Fatalf("a retried node must apply again: applies = %d", f.applyCount())
	}
	f.now = f.now.Add(10 * time.Second)
	f.offer("r1", "0.5.1", f.future())
	time.Sleep(50 * time.Millisecond)
	if f.applyCount() != 2 {
		t.Fatalf("an old rollback must not re-trigger the apply: applies = %d", f.applyCount())
	}
}

func TestRolloutAgentBusySlot(t *testing.T) {
	f := newAgentFixture(t)
	if _, err := f.slot.begin(); err != nil {
		t.Fatal(err)
	}
	f.offer("r1", "0.5.1", f.future())
	if r := f.a.Report(); r == nil || r.State != "error" || r.Class != "busy" {
		t.Fatalf("report = %+v", r)
	}
	if f.applyCount() != 0 {
		t.Fatal("applied while the slot was busy")
	}
}

func TestRolloutAgentBusyWhenUpdatePending(t *testing.T) {
	f := newAgentFixture(t)
	if err := update.SaveState(f.paths.dir(), update.State{Pending: &update.Pending{Version: "0.5.9", From: "0.5.0"}}); err != nil {
		t.Fatal(err)
	}
	f.offer("r1", "0.5.1", f.future())
	if r := f.a.Report(); r == nil || r.Class != "busy" {
		t.Fatalf("report = %+v", r)
	}
	if busy, _ := f.slot.progress(); busy {
		t.Fatal("slot leaked by a busy offer")
	}
}

func TestRolloutAgentBusyOfferCanBeRetried(t *testing.T) {
	f := newAgentFixture(t)
	done, _ := f.slot.begin()
	f.offer("r1", "0.5.1", f.future())
	done(nil)
	f.now = f.now.Add(time.Minute)
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.waitState("done")
}

func TestRolloutAgentClassifiesErrors(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		class string
		state string
	}{
		{"bad signature", fmt.Errorf("wrapped: %w", update.ErrBadSignature), "verify", "error"},
		{"malformed", update.ErrMalformed, "verify", "error"},
		{"smoke", smokeFailure{errors.New("update: new binary did not run")}, "smoke", "error"},
		{"already installed", fmt.Errorf("x: %w", update.ErrAlreadyInstalled), "policy", "error"},
		{"downgrade", update.ErrDowngrade, "policy", "error"},
		{"known bad", errKnownBad, "policy", "error"},
		{"in progress", errUpdateInProgress, "busy", "error"},
		{"slot", errUpdateAlreadyRunning, "busy", "error"},
		{"net", &url.Error{Op: "Get", URL: "https://m", Err: &net.OpError{Op: "dial"}}, "transport", "error"},
		{"deadline", context.DeadlineExceeded, "transport", "error"},
		{"not found", update.ErrNotFound, "transport", "error"},
		{"other", errors.New("disk full"), "local", "error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.result = c.err
			f.offer("r1", "0.5.1", f.future())
			r := f.waitState(c.state)
			if r.Class != c.class || r.Error == "" {
				t.Fatalf("report = %+v", r)
			}
			if busy, _ := f.slot.progress(); busy {
				t.Fatal("slot leaked")
			}
		})
	}
}

func TestRolloutAgentCancelBeforeSwap(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.cancel("r1")
	r := f.waitState("cancelled")
	if r.Class != "cancelled" {
		t.Fatalf("report = %+v", r)
	}
	if busy, _ := f.slot.progress(); busy {
		t.Fatal("slot leaked")
	}
}

func TestRolloutAgentCancelOtherRolloutIgnored(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.cancel("r2")
	close(f.gate)
	f.waitState("done")
}

func TestRolloutAgentCancelAfterSwapHasNoEffect(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	f.onApply = func(context.Context) {
		update.SaveState(f.paths.dir(), update.State{Pending: &update.Pending{Version: "0.5.1", From: "0.5.0", Origin: "fleet:r1"}})
	}
	f.offer("r1", "0.5.1", f.future())
	f.waitStarted()
	f.cancel("r1")
	if r := f.a.Report(); r.State != "accepted" {
		t.Fatalf("a cancel after the swap changed the record: %+v", r)
	}
	close(f.gate)
	f.waitState("done")
}

func TestRolloutAgentHandleFrameDoesNotBlock(t *testing.T) {
	f := newAgentFixture(t)
	f.gate = make(chan struct{})
	done := make(chan struct{})
	go func() { f.offer("r1", "0.5.1", f.future()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleFrame blocked on the apply")
	}
	f.waitStarted()
	close(f.gate)
	f.waitState("done")
}

func TestRolloutAgentIgnoresOtherFrames(t *testing.T) {
	f := newAgentFixture(t)
	f.a.HandleFrame(fleet.Frame{Type: "lease"})
	f.a.HandleFrame(fleet.Frame{Type: fleet.FrameUpdateOffer, Data: []byte("{")})
	if f.a.Report() != nil {
		t.Fatal("record from a non-offer frame")
	}
}

func TestRolloutAgentSourceBeatsUpdateSourceNone(t *testing.T) {
	f := newAgentFixture(t)
	f.cfg.Update.Source = "none"
	u := f.a.updaterFor(f.cfg, "r1")
	u.paths = f.paths
	if err := u.preflightApply(f.cfg, applyOptions{Version: "0.5.1", Origin: "fleet:r1"}); err != nil {
		t.Fatalf("preflight with update.source=none: %v", err)
	}
	if u.actor != "fleet:r1" {
		t.Fatalf("actor = %q", u.actor)
	}
}

func TestRolloutAgentReportSurvivesRestart(t *testing.T) {
	f := newAgentFixture(t)
	f.cfg.Update.FleetRollout = "refuse"
	f.offer("r1", "0.5.1", f.future())
	again := f.build()
	if r := again.Report(); r == nil || r.State != "declined" || r.RolloutID != "r1" {
		t.Fatalf("report after restart = %+v", r)
	}
}

func TestRolloutAgentRestartDuringApplyResolves(t *testing.T) {
	seed := func(f *agentFixture) {
		b, _ := json.Marshal(agentRecord{RolloutID: "r1", Version: "0.5.1", ReceivedAt: f.now.Unix(), State: "accepted", At: f.now.Unix()})
		os.MkdirAll(filepath.Dir(f.path), 0o700)
		os.WriteFile(f.path, b, 0o600)
	}
	t.Run("swap pending keeps accepted", func(t *testing.T) {
		f := newAgentFixture(t)
		seed(f)
		update.SaveState(f.paths.dir(), update.State{Pending: &update.Pending{Version: "0.5.1", Origin: "fleet:r1"}})
		if r := f.build().Report(); r.State != "accepted" {
			t.Fatalf("report = %+v", r)
		}
	})
	t.Run("committed result is done", func(t *testing.T) {
		f := newAgentFixture(t)
		seed(f)
		update.SaveState(f.paths.dir(), update.State{Last: &update.Result{Version: "0.5.1", Outcome: "committed", At: f.now.Unix() + 5, Origin: "fleet:r1"}})
		if r := f.build().Report(); r.State != "done" {
			t.Fatalf("report = %+v", r)
		}
	})
	t.Run("interrupted before the swap is a retryable error", func(t *testing.T) {
		f := newAgentFixture(t)
		seed(f)
		r := f.build().Report()
		if r.State != "error" || r.Class != "transport" {
			t.Fatalf("report = %+v", r)
		}
	})
}

func TestStartFleetChildHandlesUpdateOffer(t *testing.T) {
	mrt, _ := startTestMaster(t, "127.0.0.1")
	m := mrt.provider.master
	plain, _, err := m.tokens.Create(time.Hour, 1, nil, "agent-test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cdir := t.TempDir()
	code := fleet.EncodeJoin(fleet.JoinInfo{URL: "https://" + m.listen, Token: plain, Pin: m.pin})
	res, err := fleet.Join(context.Background(), code, "child", "v-test", nil, fleetChildDir(cdir))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Fleet.Role = config.RoleChild
	cfg.Fleet.MasterURL = "https://" + m.listen
	cfg.Fleet.CAPin = m.pin
	cfg.FastInterval = 1
	cfg.Update.FleetRollout = "refuse"
	d, _ := testDeps(t, cdir)
	d.getCfg = func() *config.Config { return cfg }
	rt := startFleet(context.Background(), cfg, d)
	defer rt.stop()
	waitUntil(t, "child stream connected", func() bool { return m.hub.Connected(res.NodeID) })

	data, _ := json.Marshal(fleet.UpdateOfferData{RolloutID: "r1", Version: "0.5.1", Expires: time.Now().Add(time.Minute).Unix()})
	if !m.hub.Push(res.NodeID, fleet.Frame{Type: fleet.FrameUpdateOffer, Data: data}) {
		t.Fatal("offer not pushed")
	}
	waitUntil(t, "child recorded the offer", func() bool {
		r := readAgentRecord(t, filepath.Join(fleetChildDir(cdir), "rollout.json"))
		return r != nil && r.State == "declined"
	})
	waitUntil(t, "master saw the offer outcome in a live update", func() bool {
		r := m.rollout.reportOf(res.NodeID)
		return r != nil && r.Offer != nil && r.Offer.State == "declined" && r.Offer.RolloutID == "r1"
	})
}
