package rollout

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

type fx struct {
	t   *testing.T
	r   Rollout
	in  Inputs
	s   Settings
	now time.Time
}

func newFx(t *testing.T) *fx {
	s := DefaultSettings()
	s.BatchSize = "2"
	f := &fx{t: t, s: s, now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	self := NodeInput{ID: "m", Name: "m", Self: true, Link: LinkOnline, Report: rep("0.6.0", "stable")}
	f.in = Inputs{
		Cached:  true,
		Release: ReleaseInfo{Version: "0.7.0", Channel: "stable", MinUpgradeFrom: "0.5.0"},
		Nodes: []NodeInput{
			self,
			node("c1", rep("0.6.0", "stable"), "canary"),
			node("a", rep("0.6.0", "stable")),
			node("b", rep("0.6.0", "stable")),
			node("d", rep("0.6.0", "stable")),
		},
	}
	f.r = Rollout{ID: "r1", Version: "0.7.0", Channel: "stable", Phase: PhaseWaiting, CreatedAt: f.now.Unix()}
	return f
}

func (f *fx) step(d time.Duration) []Action {
	f.now = f.now.Add(d)
	r, acts := Step(f.r, f.in, f.s, f.now)
	f.r = r
	return acts
}

func (f *fx) n(id string) *NodeInput {
	for i := range f.in.Nodes {
		if f.in.Nodes[i].ID == id {
			return &f.in.Nodes[i]
		}
	}
	f.t.Fatalf("no node %s", id)
	return nil
}

func (f *fx) state(id string) NodeState {
	if id == "m" {
		return f.r.Self.State
	}
	rec := f.r.Nodes[id]
	if rec == nil {
		f.t.Fatalf("no record for %s", id)
	}
	return rec.State
}

func (f *fx) offerState(id, state string, class ErrorClass, errText string) {
	f.n(id).Report.Offer = &OfferReport{RolloutID: "r1", Version: "0.7.0", State: state, Class: class, Error: errText, At: f.now.Unix()}
}

func (f *fx) accept(id string) { f.offerState(id, OfferAccepted, "", "") }

func (f *fx) commit(id string) {
	r := f.n(id).Report
	r.Running = "0.7.0"
	r.Pending = nil
	r.Last = &ResultReport{Version: "0.7.0", From: "0.6.0", Outcome: "committed", At: f.now.Unix()}
}

func (f *fx) rollback(id string) {
	r := f.n(id).Report
	r.Pending = nil
	r.Last = &ResultReport{Version: "0.7.0", From: "0.6.0", Outcome: "rolled_back", Detail: "health gate", At: f.now.Unix()}
}

func (f *fx) pending(id string) {
	f.n(id).Report.Pending = &PendingReport{Version: "0.7.0", Phase: "swapped", Origin: "fleet:r1"}
}

func (f *fx) startToCanary() {
	f.s.IncludeMaster = false
	f.step(time.Second)
}

func (f *fx) finish(ids ...string) {
	f.step(time.Second)
	for _, id := range ids {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(31 * time.Minute)
}

func kinds(acts []Action) []string {
	var out []string
	for _, a := range acts {
		if a.Kind == ActAudit || a.Kind == ActNotify {
			continue
		}
		s := string(a.Kind)
		if a.NodeID != "" {
			s += ":" + a.NodeID
		}
		out = append(out, s)
	}
	return out
}

func has(acts []Action, kind ActionKind, node string) bool {
	for _, a := range acts {
		if a.Kind == kind && a.NodeID == node {
			return true
		}
	}
	return false
}

func hasEvent(acts []Action, ev string) bool {
	for _, a := range acts {
		if a.Event == ev {
			return true
		}
	}
	return false
}

func TestStepWaitingEnsuresCache(t *testing.T) {
	f := newFx(t)
	f.in.Cached = false
	acts := f.step(time.Second)
	if f.r.Phase != PhaseWaiting || !reflect.DeepEqual(kinds(acts), []string{"ensure_cached"}) {
		t.Fatalf("phase %s acts %v", f.r.Phase, kinds(acts))
	}
	f.in.Cached = true
	if f.step(time.Second); f.r.Phase == PhaseWaiting {
		t.Fatal("must leave waiting once cached")
	}
}

func TestStepWaitingForWindow(t *testing.T) {
	f := newFx(t)
	f.s.Window = Window{From: "01:00", To: "02:00"}
	if acts := f.step(time.Second); f.r.Phase != PhaseWaiting || len(acts) != 0 {
		t.Fatalf("closed window must hold: %s %v", f.r.Phase, acts)
	}
	f.s.Window = Window{}
	if f.step(time.Second); f.r.Phase != PhaseMaster {
		t.Fatalf("phase %s", f.r.Phase)
	}
}

func TestStepPausedWaitingDoesNothing(t *testing.T) {
	f := newFx(t)
	f.r.Paused = true
	if acts := f.step(time.Second); f.r.Phase != PhaseWaiting || len(acts) != 0 {
		t.Fatalf("%s %v", f.r.Phase, acts)
	}
}

func TestStepStartFreezesPlanAndAppliesMaster(t *testing.T) {
	f := newFx(t)
	f.n("d").Report = nil
	acts := f.step(time.Second)
	if f.r.Phase != PhaseMaster || f.r.Self.State != NodeApplying {
		t.Fatalf("phase %s self %+v", f.r.Phase, f.r.Self)
	}
	if got := kinds(acts); !reflect.DeepEqual(got, []string{"apply_self:master"}) {
		t.Fatalf("acts %v", got)
	}
	if !reflect.DeepEqual(f.r.Canary, []string{"c1"}) || !reflect.DeepEqual(f.r.Batches, [][]string{{"a", "b"}}) {
		t.Fatalf("plan canary %v batches %v", f.r.Canary, f.r.Batches)
	}
	if f.r.Nodes["d"].State != NodeSkipped || f.r.Nodes["d"].Skip != SkipUnsupported {
		t.Fatalf("d = %+v", f.r.Nodes["d"])
	}
	if f.r.Nodes["a"].State != NodePending || f.r.StartedAt != f.now.Unix() {
		t.Fatalf("a = %+v started %d", f.r.Nodes["a"], f.r.StartedAt)
	}
	var notified bool
	for _, a := range acts {
		if a.Kind == ActNotify && strings.Contains(a.Detail, "started") && strings.Contains(a.Detail, "4 nodes") {
			notified = true
		}
	}
	if !notified {
		t.Fatalf("no start notification: %+v", acts)
	}
}

func TestStepSkipMasterPaths(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*fx)
		skip SkipReason
	}{
		{"excluded", func(f *fx) { f.s.IncludeMaster = false }, SkipExcluded},
		{"channel off", func(f *fx) { f.n("m").Report.Channel = "off" }, SkipChannel},
		{"current", func(f *fx) { f.n("m").Report.Running = "0.7.0" }, SkipCurrent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFx(t)
			c.mod(f)
			acts := f.step(time.Second)
			if f.r.Self.State != NodeSkipped || f.r.Self.Skip != c.skip {
				t.Fatalf("self %+v", f.r.Self)
			}
			if f.r.Phase != PhaseCanary || !has(acts, ActOffer, "c1") || hasKind(acts, ActApplySelf) {
				t.Fatalf("phase %s acts %v", f.r.Phase, kinds(acts))
			}
		})
	}
}

func TestStepMasterWaitsForWindowToApply(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	f.r.Self.State = NodePending
	f.s.Window = Window{From: "01:00", To: "02:00"}
	if acts := f.step(time.Second); hasKind(acts, ActApplySelf) || f.r.Self.State != NodePending {
		t.Fatalf("closed window must not apply master: %v", kinds(acts))
	}
}

func TestStepMasterResolution(t *testing.T) {
	t.Run("pending keeps waiting", func(t *testing.T) {
		f := newFx(t)
		f.step(time.Second)
		f.pending("m")
		f.n("m").Report.Running = "0.7.0"
		f.step(time.Minute)
		if f.r.Self.State != NodeApplying || f.r.Phase != PhaseMaster {
			t.Fatalf("self %+v", f.r.Self)
		}
	})
	t.Run("committed soaks then healthy", func(t *testing.T) {
		f := newFx(t)
		f.step(time.Second)
		f.commit("m")
		f.step(time.Second)
		if f.r.Self.State != NodeSoaking || f.r.Phase != PhaseMaster {
			t.Fatalf("self %+v", f.r.Self)
		}
		f.step(9 * time.Minute)
		if f.r.Self.State != NodeSoaking {
			t.Fatal("soak not over")
		}
		acts := f.step(2 * time.Minute)
		if f.r.Self.State != NodeHealthy || f.r.Phase != PhaseCanary || !has(acts, ActOffer, "c1") {
			t.Fatalf("self %+v phase %s acts %v", f.r.Self, f.r.Phase, kinds(acts))
		}
	})
	t.Run("rolled back pauses and alerts", func(t *testing.T) {
		f := newFx(t)
		f.step(time.Second)
		f.rollback("m")
		acts := f.step(time.Second)
		if f.r.Self.State != NodeFailed || !f.r.Paused || f.r.PauseReason != "failure" || !hasKind(acts, ActAlert) {
			t.Fatalf("self %+v paused %v acts %v", f.r.Self, f.r.Paused, kinds(acts))
		}
		if has(acts, ActOffer, "c1") {
			t.Fatal("no offers while paused")
		}
	})
	t.Run("never started times out", func(t *testing.T) {
		f := newFx(t)
		f.step(time.Second)
		f.step(19 * time.Minute)
		if f.r.Self.State != NodeApplying {
			t.Fatalf("self %+v", f.r.Self)
		}
		acts := f.step(2 * time.Minute)
		if f.r.Self.State != NodeFailed || !strings.Contains(f.r.Self.Reason, "timed out") || !hasKind(acts, ActAlert) {
			t.Fatalf("self %+v acts %v", f.r.Self, kinds(acts))
		}
	})
	t.Run("stale result from before the apply is ignored", func(t *testing.T) {
		f := newFx(t)
		f.n("m").Report.Last = &ResultReport{Version: "0.7.0", Outcome: "rolled_back", At: f.now.Unix() - 3600}
		f.step(time.Second)
		f.step(time.Minute)
		if f.r.Self.State != NodeApplying {
			t.Fatalf("self %+v", f.r.Self)
		}
	})
}

func TestStepCanaryThenBatches(t *testing.T) {
	f := newFx(t)
	acts := f.step(time.Second)
	f.commit("m")
	f.step(time.Second)
	f.step(11 * time.Minute)
	if f.r.Self.State != NodeHealthy {
		t.Fatal("master not healthy")
	}
	if f.state("c1") != NodeOffered {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
	_ = acts
	if f.state("a") != NodePending {
		t.Fatal("batch must wait for the canary")
	}
	f.accept("c1")
	f.step(time.Second)
	if f.state("c1") != NodeApplying {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
	f.pending("c1")
	f.step(time.Second)
	f.commit("c1")
	f.step(time.Second)
	if f.state("c1") != NodeSoaking {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
	f.step(20 * time.Minute)
	if f.state("c1") != NodeSoaking || f.state("a") != NodePending {
		t.Fatal("canary soak is 30m")
	}
	acts = f.step(11 * time.Minute)
	if f.state("c1") != NodeHealthy || f.r.Phase != PhaseBatches {
		t.Fatalf("c1 %+v phase %s", f.r.Nodes["c1"], f.r.Phase)
	}
	if !has(acts, ActOffer, "a") || !has(acts, ActOffer, "b") || has(acts, ActOffer, "d") {
		t.Fatalf("first batch is a,b: %v", kinds(acts))
	}
	for _, id := range []string{"a", "b"} {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(11 * time.Minute)
	if f.state("a") != NodeHealthy || f.state("b") != NodeHealthy {
		t.Fatal("batch 1 not healthy")
	}
	f.step(time.Second)
	if f.state("d") != NodeSkipped && f.state("d") != NodeOffered {
		t.Fatalf("d %+v", f.r.Nodes["d"])
	}
}

func TestStepOfferedThroughHealthyToCatchupComplete(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.step(time.Second)
	f.finish("a", "b")
	if f.r.Phase != PhaseBatches || f.state("c1") != NodeOffered {
		t.Fatalf("phase %s c1 %v", f.r.Phase, f.state("c1"))
	}
	f.accept("c1")
	f.commit("c1")
	f.accept("d")
	f.commit("d")
	f.step(time.Second)
	acts := f.step(11 * time.Minute)
	if f.r.Phase != PhaseCatchup {
		t.Fatalf("phase %s", f.r.Phase)
	}
	var done bool
	for _, a := range acts {
		if a.Kind == ActNotify && strings.Contains(a.Detail, "complete") {
			done = true
		}
	}
	if !done || !hasEvent(acts, EventComplete) {
		t.Fatalf("missing completion: %+v", acts)
	}
	if acts := f.step(time.Minute); hasEvent(acts, EventComplete) {
		t.Fatal("completion is announced once")
	}
}

func TestStepReofferAfter30s(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	if f.state("c1") != NodeOffered {
		t.Fatal("not offered")
	}
	if acts := f.step(20 * time.Second); has(acts, ActOffer, "c1") {
		t.Fatal("too early to re-offer")
	}
	acts := f.step(15 * time.Second)
	if !has(acts, ActOffer, "c1") {
		t.Fatalf("expected re-offer: %v", kinds(acts))
	}
	f.accept("c1")
	f.step(time.Second)
	if acts := f.step(time.Minute); has(acts, ActOffer, "c1") {
		t.Fatal("acknowledged offer must not be repeated")
	}
}

func TestStepOfferedCanaryGoingUnreachableIsNotDeferred(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.n("c1").Link = LinkDown
	acts := f.step(5 * time.Second)
	if f.state("c1") != NodeOffered || has(acts, ActCancel, "c1") {
		t.Fatalf("c1 %+v acts %v", f.r.Nodes["c1"], kinds(acts))
	}
	acts = f.step(time.Minute)
	if hasKind(acts, ActOffer) || f.r.Phase != PhaseCanary || f.r.Paused {
		t.Fatalf("batches wait for the canary: phase %s acts %v", f.r.Phase, kinds(acts))
	}
	f.n("c1").Link = LinkOnline
	f.rollback("c1")
	acts = f.step(time.Second)
	if f.state("c1") != NodeFailed || !f.r.Paused || !hasKind(acts, ActAlert) || hasKind(acts, ActOffer) {
		t.Fatalf("the result it reports on return decides: %+v paused %v %v", f.r.Nodes["c1"], f.r.Paused, kinds(acts))
	}
}

func TestStepOfferedCanaryUnreachablePastNodeTimeoutFails(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.n("c1").Link = LinkDown
	f.step(5 * time.Second)
	acts := f.step(21 * time.Minute)
	if f.state("c1") != NodeFailed || !f.r.Paused || !hasKind(acts, ActAlert) {
		t.Fatalf("%+v paused %v", f.r.Nodes["c1"], f.r.Paused)
	}
}

func TestStepOfferedBatchNodeUnreachableThenRolledBackCountsAsFailure(t *testing.T) {
	f := newFx(t)
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.startToCanary()
	f.n("b").Link = LinkDown
	f.step(time.Minute)
	if f.state("b") != NodeOffered {
		t.Fatalf("b %v", f.state("b"))
	}
	f.n("b").Link = LinkOnline
	f.rollback("b")
	f.step(time.Second)
	if f.state("b") != NodeFailed || f.r.Failures != 1 {
		t.Fatalf("b %+v failures %d", f.r.Nodes["b"], f.r.Failures)
	}
}

func TestStepCanaryOfflineAtStartBlocksBatchesUntilItIsBack(t *testing.T) {
	f := newFx(t)
	f.n("c1").Link = LinkDown
	f.startToCanary()
	if f.state("c1") != NodeDeferred || !strings.Contains(f.r.Nodes["c1"].Reason, "hold") {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
	acts := f.step(time.Hour)
	if hasKind(acts, ActOffer) || f.r.Phase != PhaseCanary {
		t.Fatalf("no batch before a canary passed: phase %s %v", f.r.Phase, kinds(acts))
	}
	f.n("c1").Link = LinkOnline
	acts = f.step(time.Second)
	if !has(acts, ActOffer, "c1") || f.state("c1") != NodeOffered || hasKind(acts, ActAlert) {
		t.Fatalf("the canary is offered when it is back: %v", kinds(acts))
	}
}

func TestStepDeferredCanaryIsNotOfferedWhilePaused(t *testing.T) {
	f := newFx(t)
	f.n("c1").Link = LinkDown
	f.startToCanary()
	f.r, _ = Pause(f.r, "", "alice", f.now)
	f.n("c1").Link = LinkOnline
	if acts := f.step(time.Second); hasKind(acts, ActOffer) {
		t.Fatalf("%v", kinds(acts))
	}
}

func TestStepHeldDeferredCanaryLetsTheRolloutProceed(t *testing.T) {
	f := newFx(t)
	f.n("c1").Link = LinkDown
	f.startToCanary()
	f.in.Holds = Holds{"c1": {Reason: "decommissioning"}}
	f.step(time.Second)
	acts := f.step(time.Second)
	if f.state("c1") != NodeSkipped || f.r.Nodes["c1"].Skip != SkipHeld || f.r.Phase != PhaseBatches || !has(acts, ActOffer, "a") {
		t.Fatalf("c1 %+v phase %s %v", f.r.Nodes["c1"], f.r.Phase, kinds(acts))
	}
}

func TestStepOfflineAtBatchStartDefers(t *testing.T) {
	f := newFx(t)
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.n("b").Link = LinkDown
	f.startToCanary()
	if f.state("b") != NodeDeferred || f.state("a") != NodeOffered {
		t.Fatalf("a %v b %v", f.state("a"), f.state("b"))
	}
}

func TestStepStaleResetsSoakDownFails(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.commit("c1")
	f.step(time.Second)
	f.step(25 * time.Minute)
	f.n("c1").Link = LinkStale
	f.step(time.Second)
	f.n("c1").Link = LinkOnline
	f.step(25 * time.Minute)
	if f.state("c1") != NodeSoaking {
		t.Fatalf("stale must restart the soak: %+v", f.r.Nodes["c1"])
	}
	f.n("c1").Link = LinkLagging
	f.step(6 * time.Minute)
	if f.state("c1") != NodeHealthy {
		t.Fatalf("lagging still counts: %+v", f.r.Nodes["c1"])
	}

	g := newFx(t)
	g.startToCanary()
	g.accept("c1")
	g.commit("c1")
	g.step(time.Second)
	g.n("c1").Link = LinkDown
	acts := g.step(time.Minute)
	if g.state("c1") != NodeFailed || !g.r.Paused || !hasKind(acts, ActAlert) {
		t.Fatalf("down in soak must fail: %+v acts %v", g.r.Nodes["c1"], kinds(acts))
	}
}

func TestStepNodeTimeout(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.step(time.Second)
	f.step(19 * time.Minute)
	if f.state("c1") != NodeApplying {
		t.Fatal("too early")
	}
	f.step(2 * time.Minute)
	if f.state("c1") != NodeFailed || !strings.Contains(f.r.Nodes["c1"].Reason, "timed out") {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
}

func TestStepNodeTimeoutWhileOffered(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.step(21 * time.Minute)
	if f.state("c1") != NodeFailed {
		t.Fatalf("an offer never acknowledged must time out: %+v", f.r.Nodes["c1"])
	}
}

func TestStepOfferClassMapping(t *testing.T) {
	cases := []struct {
		name    string
		state   string
		class   ErrorClass
		errText string
		want    NodeState
		pause   bool
	}{
		{"verify", OfferError, ClassVerify, "bad signature", NodeFailed, true},
		{"smoke", OfferError, ClassSmoke, "smoke", NodeFailed, true},
		{"local", OfferError, ClassLocal, "disk full", NodeFailed, true},
		{"already installed", OfferError, ClassPolicy, "update: this version is already installed", NodeSoaking, false},
		{"other policy", OfferDeclined, ClassPolicy, "refuses fleet rollouts", NodeSkipped, false},
		{"busy", OfferError, ClassBusy, "update in progress", NodeOffered, false},
		{"transport", OfferError, ClassTransport, "dial tcp", NodeOffered, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFx(t)
			f.s.CanaryCount = 0
			f.n("c1").Tags = nil
			f.s.BatchSize = "1"
			f.startToCanary()
			f.step(time.Second)
			if c.name == "already installed" {
				f.n("a").Report.Running = "0.7.0"
			}
			f.offerState("a", c.state, c.class, c.errText)
			f.step(time.Second)
			rec := f.r.Nodes["a"]
			if rec.State != c.want {
				t.Fatalf("state %s, want %s (%+v)", rec.State, c.want, rec)
			}
			if f.r.Paused != c.pause {
				t.Fatalf("paused = %v", f.r.Paused)
			}
		})
	}
}

func TestStepBusyBacksOffThenReoffers(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.offerState("c1", OfferError, ClassBusy, "busy")
	f.step(time.Second)
	if acts := f.step(30 * time.Second); has(acts, ActOffer, "c1") {
		t.Fatal("backoff is 60s")
	}
	acts := f.step(40 * time.Second)
	if !has(acts, ActOffer, "c1") {
		t.Fatalf("expected re-offer after backoff: %v", kinds(acts))
	}
	if acts := f.step(time.Second); has(acts, ActOffer, "c1") || f.state("c1") != NodeOffered {
		t.Fatal("the same error report must not retrigger a backoff loop")
	}
}

func TestStepMaxFailuresBudget(t *testing.T) {
	setup := func(max int) *fx {
		f := newFx(t)
		f.s.IncludeMaster = false
		f.s.CanaryCount = 0
		f.n("c1").Tags = nil
		f.s.MaxFailures = max
		f.s.BatchSize = "4"
		f.step(time.Second)
		return f
	}
	f := setup(0)
	f.offerState("a", OfferError, ClassVerify, "x")
	f.step(time.Second)
	if !f.r.Paused || f.r.PauseReason != "failure" || f.r.Failures != 1 {
		t.Fatalf("max_failures=0 pauses on the first failure: %+v", f.r)
	}

	g := setup(2)
	for i, id := range []string{"a", "b"} {
		g.offerState(id, OfferError, ClassVerify, "x")
		g.step(time.Second)
		if g.r.Paused || g.r.Failures != i+1 {
			t.Fatalf("failure %d within budget must not pause: %+v", i+1, g.r)
		}
	}
	g.offerState("c1", OfferError, ClassVerify, "x")
	acts := g.step(time.Second)
	if !g.r.Paused || !hasKind(acts, ActAlert) {
		t.Fatalf("third failure must pause: %+v", g.r)
	}
}

func TestStepCanaryFailureAlwaysPauses(t *testing.T) {
	f := newFx(t)
	f.s.MaxFailures = 5
	f.startToCanary()
	f.accept("c1")
	f.rollback("c1")
	acts := f.step(time.Second)
	if f.state("c1") != NodeFailed || !f.r.Paused || !hasKind(acts, ActAlert) {
		t.Fatalf("c1 %+v paused %v", f.r.Nodes["c1"], f.r.Paused)
	}
	if !strings.Contains(f.r.Nodes["c1"].Reason, "health gate") {
		t.Fatalf("reason %q should carry the rollback detail", f.r.Nodes["c1"].Reason)
	}
}

func TestStepFailureCancelsUnstartedOffers(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "4"
	f.step(time.Second)
	f.accept("a")
	f.offerState("b", OfferError, ClassVerify, "bad sig")
	acts := f.step(time.Second)
	if !f.r.Paused {
		t.Fatal("not paused")
	}
	if !has(acts, ActCancel, "c1") || !has(acts, ActCancel, "d") || has(acts, ActCancel, "a") {
		t.Fatalf("cancel only unacknowledged offers: %v", kinds(acts))
	}
	if f.state("c1") != NodePending || f.state("a") != NodeApplying {
		t.Fatalf("c1 %v a %v", f.state("c1"), f.state("a"))
	}
}

func TestStepSecondFailureWhilePausedAddsAlertEvent(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "4"
	f.step(time.Second)
	f.accept("a")
	f.offerState("b", OfferError, ClassVerify, "x")
	f.step(time.Second)
	f.rollback("a")
	acts := f.step(time.Second)
	if !hasKind(acts, ActAlert) || f.r.Failures != 2 {
		t.Fatalf("a late failure must reach the incident: failures %d %v", f.r.Failures, kinds(acts))
	}
}

func TestStepWindowClosedMidBatchIssuesNoOffers(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "2"
	f.step(time.Second)
	for _, id := range []string{"a", "b"} {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(11 * time.Minute)
	f.step(time.Second)
	f.s.Window = Window{From: "01:00", To: "02:00"}
	acts := f.step(time.Minute)
	if len(acts) != 0 {
		t.Fatalf("closed window: %v", kinds(acts))
	}
	f.s.Window = Window{}
	if acts := f.step(time.Minute); len(acts) == 0 && f.state("c1") == NodePending {
		t.Fatal("reopened window must resume")
	}
}

func TestStepWindowClosedLetsApplyingNodesFinish(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.step(time.Second)
	f.s.Window = Window{From: "01:00", To: "02:00"}
	f.commit("c1")
	f.step(time.Second)
	if f.state("c1") != NodeSoaking {
		t.Fatalf("an applying node finishes outside the window: %+v", f.r.Nodes["c1"])
	}
}

func TestStepNoOffersUntilCached(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.commit("c1")
	f.step(time.Second)
	f.step(31 * time.Minute)
	f.in.Cached = false
	acts := f.step(time.Second)
	if has(acts, ActOffer, "a") || !hasKind(acts, ActEnsureCache) {
		t.Fatalf("an uncached arch must hold offers and ask for the cache: %v", kinds(acts))
	}
}

func hasKind(acts []Action, k ActionKind) bool {
	for _, a := range acts {
		if a.Kind == k {
			return true
		}
	}
	return false
}

func TestStepOfferTimeRecheckSkips(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.n("a").Report.Running = "0.7.0"
	f.step(time.Second)
	if f.state("a") != NodeSkipped || f.r.Nodes["a"].Skip != SkipCurrent {
		t.Fatalf("a %+v", f.r.Nodes["a"])
	}
}

func TestStepPendingOriginDetectsApplyWithoutAck(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.pending("c1")
	f.step(time.Second)
	if f.state("c1") != NodeApplying {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
}

func TestStepCatchup(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "10"
	f.n("d").Link = LinkDown
	f.step(time.Second)
	for _, id := range []string{"a", "b", "c1"} {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(11 * time.Minute)
	if f.r.Phase != PhaseCatchup || f.state("d") != NodeDeferred {
		t.Fatalf("phase %s d %v", f.r.Phase, f.state("d"))
	}

	f.in.Nodes = append(f.in.Nodes, node("e", rep("0.6.0", "stable")), node("f", rep("0.6.0", "stable")))
	f.n("d").Link = LinkOnline
	acts := f.step(time.Second)
	offers := 0
	for _, a := range acts {
		if a.Kind == ActOffer {
			offers++
		}
	}
	if offers != 1 || !has(acts, ActOffer, "d") {
		t.Fatalf("catchup offers one node at a time, deferred first: %v", kinds(acts))
	}
	if acts := f.step(time.Second); hasKind(acts, ActOffer) && !has(acts, ActOffer, "d") {
		t.Fatalf("must wait for d: %v", kinds(acts))
	}
	f.accept("d")
	f.commit("d")
	f.step(time.Second)
	acts = f.step(11 * time.Minute)
	if f.state("d") != NodeHealthy {
		t.Fatalf("d %+v", f.r.Nodes["d"])
	}
	if !has(acts, ActOffer, "e") || has(acts, ActOffer, "f") {
		t.Fatalf("next newcomer: %v", kinds(acts))
	}
	if f.r.Phase != PhaseCatchup {
		t.Fatalf("phase %s", f.r.Phase)
	}
}

func TestStepCatchupWindowAndRelease(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "10"
	f.in.Holds = Holds{"d": {Reason: "freeze"}}
	f.step(time.Second)
	if f.r.Nodes["d"].Skip != SkipHeld {
		t.Fatalf("d %+v", f.r.Nodes["d"])
	}
	for _, id := range []string{"a", "b", "c1"} {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(11 * time.Minute)
	f.s.Window = Window{From: "01:00", To: "02:00"}
	f.in.Holds = nil
	if acts := f.step(time.Second); hasKind(acts, ActOffer) {
		t.Fatal("catchup waits for the window")
	}
	f.s.Window = Window{}
	if acts := f.step(time.Second); !has(acts, ActOffer, "d") {
		t.Fatalf("released node is offered: %v", kinds(acts))
	}
}

func TestStepCatchupFailurePauses(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "10"
	f.n("d").Link = LinkDown
	f.step(time.Second)
	for _, id := range []string{"a", "b", "c1"} {
		f.accept(id)
		f.commit(id)
	}
	f.step(time.Second)
	f.step(11 * time.Minute)
	f.n("d").Link = LinkOnline
	f.step(time.Second)
	f.offerState("d", OfferError, ClassVerify, "x")
	f.step(time.Second)
	if !f.r.Paused {
		t.Fatal("a catchup failure pauses")
	}
}

func TestStepTerminalIsInert(t *testing.T) {
	f := newFx(t)
	f.r.Phase = PhaseAborted
	if acts := f.step(time.Second); len(acts) != 0 || f.r.Phase != PhaseAborted {
		t.Fatalf("%v", acts)
	}
}

func TestStepDoesNotMutateInput(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	before := f.r
	before.Nodes = map[string]*NodeRecord{}
	for k, v := range f.r.Nodes {
		c := *v
		before.Nodes[k] = &c
	}
	Step(f.r, f.in, f.s, f.now.Add(time.Hour))
	if !reflect.DeepEqual(before.Nodes, f.r.Nodes) {
		t.Fatal("Step mutated its input")
	}
}

func TestStepCancelledOfferReturnsToPending(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.r.Paused = true
	f.offerState("c1", OfferCancelled, ClassCancelled, "")
	f.step(time.Second)
	if f.state("c1") != NodePending {
		t.Fatalf("c1 %+v", f.r.Nodes["c1"])
	}
	f.r.Paused = false
	acts := f.step(time.Second)
	if !has(acts, ActOffer, "c1") {
		t.Fatalf("a cancelled node is offered again once running: %v", kinds(acts))
	}
	if acts := f.step(time.Second); has(acts, ActOffer, "c1") {
		t.Fatal("the old cancelled report must not bounce the new offer")
	}
}
