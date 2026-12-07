package rollout

import (
	"testing"
	"time"
)

func TestPauseCancelsUnstartedOffers(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "4"
	f.step(time.Second)
	f.accept("a")
	f.step(time.Second)
	r, acts := Pause(f.r, "maintenance", "alice", f.now)
	if !r.Paused || r.PauseReason != "maintenance" || r.PausedBy != "alice" || r.PausedAt != f.now.Unix() {
		t.Fatalf("%+v", r)
	}
	if !has(acts, ActCancel, "b") || !has(acts, ActCancel, "c1") || has(acts, ActCancel, "a") {
		t.Fatalf("acts %v", kinds(acts))
	}
	if r.Nodes["b"].State != NodePending || r.Nodes["a"].State != NodeApplying {
		t.Fatalf("a %v b %v", r.Nodes["a"].State, r.Nodes["b"].State)
	}
	if !hasEvent(acts, EventPause) {
		t.Fatal("pause is audited")
	}
	f.r = r
	if acts := f.step(time.Hour); hasKind(acts, ActOffer) {
		t.Fatal("no offers while paused")
	}
	if f.state("b") != NodePending {
		t.Fatal("b must stay pending")
	}
}

func TestPauseTwiceAndTerminalAreNoOps(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	r, _ := Pause(f.r, "one", "alice", f.now)
	r2, acts := Pause(r, "two", "bob", f.now)
	if r2.PauseReason != "one" || len(acts) != 0 {
		t.Fatalf("%+v %v", r2, acts)
	}
	f.r.Phase = PhaseAborted
	if _, acts := Pause(f.r, "x", "a", f.now); len(acts) != 0 {
		t.Fatal("terminal")
	}
}

func TestResumeRecoversAndContinues(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.rollback("c1")
	f.step(time.Second)
	if !f.r.Paused {
		t.Fatal("setup")
	}
	r, acts := Resume(f.r, "alice", f.now)
	if r.Paused || r.PauseReason != "" || r.PausedBy != "" || !hasKind(acts, ActRecover) || !hasEvent(acts, EventResume) {
		t.Fatalf("%+v %v", r, acts)
	}
	f.r = r
	acts = f.step(time.Second)
	if f.r.Phase != PhaseBatches || !has(acts, ActOffer, "a") {
		t.Fatalf("a failed canary no longer blocks after resume: phase %s %v", f.r.Phase, kinds(acts))
	}
}

func TestResumeWhenNotPausedIsNoOp(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	if _, acts := Resume(f.r, "alice", f.now); len(acts) != 0 {
		t.Fatalf("%v", acts)
	}
}

func TestAbortIsTerminalAndRecovers(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	r, acts := Abort(f.r, "alice", f.now)
	if r.Phase != PhaseAborted || !hasKind(acts, ActRecover) || !has(acts, ActCancel, "c1") || !hasEvent(acts, EventAbort) {
		t.Fatalf("%s %v", r.Phase, kinds(acts))
	}
	f.r = r
	if acts := f.step(time.Hour); len(acts) != 0 {
		t.Fatal("aborted is inert")
	}
	if _, acts := Abort(r, "alice", f.now); len(acts) != 0 {
		t.Fatal("abort twice")
	}
}

func TestAbortWaitingRollout(t *testing.T) {
	f := newFx(t)
	r, acts := Abort(f.r, "alice", f.now)
	if r.Phase != PhaseAborted || !hasKind(acts, ActRecover) {
		t.Fatalf("%s %v", r.Phase, acts)
	}
}

func TestRetryFailedNode(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	f.accept("c1")
	f.rollback("c1")
	f.step(time.Second)
	r, acts, err := Retry(f.r, "c1", f.now)
	if err != nil {
		t.Fatal(err)
	}
	rec := r.Nodes["c1"]
	if rec.State != NodePending || rec.Reason != "" || rec.OfferedAt != 0 || r.Failures != 0 || !hasEvent(acts, EventRetry) {
		t.Fatalf("%+v failures %d", rec, r.Failures)
	}
	f.r = r
	f.r.Paused = false
	if acts := f.step(time.Second); !has(acts, ActOffer, "c1") || f.r.Phase != PhaseCanary {
		t.Fatalf("retried canary is offered again: %s %v", f.r.Phase, kinds(acts))
	}
}

func TestRetryErrors(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	if _, _, err := Retry(f.r, "nope", f.now); err == nil {
		t.Fatal("unknown node")
	}
	if _, _, err := Retry(f.r, "c1", f.now); err == nil {
		t.Fatal("only failed nodes can be retried")
	}
}

func TestRetryCatchupNodeBecomesDeferred(t *testing.T) {
	f := newFx(t)
	f.r.Phase = PhaseCatchup
	f.r.Nodes = map[string]*NodeRecord{"z": {State: NodeFailed, Reason: "x"}}
	r, _, err := Retry(f.r, "z", f.now)
	if err != nil || r.Nodes["z"].State != NodeDeferred {
		t.Fatalf("%v %+v", err, r.Nodes["z"])
	}
}

func TestRetryMaster(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	f.rollback("m")
	f.step(time.Second)
	r, _, err := Retry(f.r, "master", f.now)
	if err != nil || r.Self.State != NodePending {
		t.Fatalf("%v %+v", err, r.Self)
	}
}

func TestSupersede(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	r, acts := Supersede(f.r, "0.8.0", f.now)
	if r.Phase != PhaseSuperseded || !hasEvent(acts, EventSuper) || !has(acts, ActCancel, "c1") {
		t.Fatalf("%s %v", r.Phase, kinds(acts))
	}
}
