package rollout

import (
	"encoding/json"
	"errors"
	"strings"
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

func (f *fx) failCanary() {
	f.startToCanary()
	f.accept("c1")
	f.rollback("c1")
	f.step(time.Second)
}

func TestResumeRefusedWhileCanaryFailed(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	if !f.r.Paused || f.r.PauseReason != PauseFailure {
		t.Fatal("setup")
	}
	r, acts, err := Resume(f.r, "alice", f.now)
	if err == nil || !strings.Contains(err.Error(), "c1") || !strings.Contains(err.Error(), "retry") || !strings.Contains(err.Error(), "abort") {
		t.Fatalf("err %v", err)
	}
	if !r.Paused || len(acts) != 0 {
		t.Fatalf("a refused resume changes nothing: %+v %v", r, acts)
	}
	var blocked *ResumeBlockedError
	if !errors.As(err, &blocked) || len(blocked.Nodes) != 1 || blocked.Nodes[0] != "c1" || blocked.Master {
		t.Fatalf("%#v", blocked)
	}
}

func TestResumeRefusedWhileMasterStageFailed(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	f.rollback("m")
	f.step(time.Second)
	if f.state("m") != NodeFailed || !f.r.Paused {
		t.Fatal("setup")
	}
	_, _, err := Resume(f.r, "alice", f.now)
	var blocked *ResumeBlockedError
	if !errors.As(err, &blocked) || !blocked.Master || !strings.Contains(err.Error(), "master") {
		t.Fatalf("err %v", err)
	}
}

func TestResumeAllowedUnderOperatorPause(t *testing.T) {
	f := newFx(t)
	f.startToCanary()
	r, _ := Pause(f.r, "", "alice", f.now)
	r, acts, err := Resume(r, "alice", f.now)
	if err != nil || r.Paused || !hasKind(acts, ActRecover) || !hasEvent(acts, EventResume) {
		t.Fatalf("%v %+v %v", err, r, acts)
	}
}

func TestResumeAllowedAfterBatchFailure(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.s.CanaryCount = 0
	f.n("c1").Tags = nil
	f.s.BatchSize = "4"
	f.step(time.Second)
	f.accept("a")
	f.offerState("b", OfferError, ClassVerify, "x")
	f.step(time.Second)
	if !f.r.Paused || f.state("b") != NodeFailed {
		t.Fatal("setup")
	}
	r, _, err := Resume(f.r, "alice", f.now)
	if err != nil || r.Paused {
		t.Fatalf("a failed batch node does not block resume: %v", err)
	}
}

func TestResumeAllowedOncePausedCanaryRetryPasses(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	r, _, err := Retry(f.r, "c1", f.now)
	if err != nil {
		t.Fatal(err)
	}
	f.r = r
	if _, _, err := Resume(f.r, "alice", f.now); err != nil {
		t.Fatalf("a retried canary is no longer failed: %v", err)
	}
}

func TestRetryWhilePausedForFailureOffersOnlyThatNode(t *testing.T) {
	f := newFx(t)
	f.s.IncludeMaster = false
	f.n("a").Tags = []string{"canary"}
	f.step(time.Second)
	f.accept("c1")
	f.rollback("c1")
	f.step(time.Second)
	if !f.r.Paused || f.state("c1") != NodeFailed || f.state("a") != NodePending {
		t.Fatalf("setup: c1 %v a %v paused %v", f.state("c1"), f.state("a"), f.r.Paused)
	}
	r, _, err := Retry(f.r, "c1", f.now)
	if err != nil {
		t.Fatal(err)
	}
	f.r = r
	acts := f.step(time.Second)
	if !has(acts, ActOffer, "c1") || has(acts, ActOffer, "a") || has(acts, ActOffer, "b") || has(acts, ActOffer, "d") {
		t.Fatalf("only the retried canary is offered: %v", kinds(acts))
	}
	if !f.r.Paused || f.r.PauseReason != PauseFailure || f.state("a") != NodePending {
		t.Fatalf("still paused, a untouched: %+v", f.r)
	}
}

func TestRetryWhileOperatorPausedOffersNothing(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	f.r.PauseReason = PauseOperator
	r, _, err := Retry(f.r, "c1", f.now)
	if err != nil {
		t.Fatal(err)
	}
	f.r = r
	if acts := f.step(time.Second); hasKind(acts, ActOffer) {
		t.Fatalf("operator pause blocks every offer: %v", kinds(acts))
	}
}

func TestRetriedCanaryRespectsWindow(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	r, _, _ := Retry(f.r, "c1", f.now)
	f.r = r
	f.s.Window = Window{Weekdays: []int{int(f.now.Weekday()+1) % 7}, From: "00:00", To: "23:59", TZ: "UTC"}
	if acts := f.step(time.Second); hasKind(acts, ActOffer) {
		t.Fatalf("closed window blocks the retried offer: %v", kinds(acts))
	}
}

func TestRetriedCanaryPassesThenResumeAllowed(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	r, _, _ := Retry(f.r, "c1", f.now)
	f.r = r
	f.step(time.Second)
	f.accept("c1")
	f.commit("c1")
	f.step(time.Second)
	f.step(31 * time.Minute)
	if f.state("c1") != NodeHealthy || !f.r.Paused {
		t.Fatalf("c1 %v paused %v", f.state("c1"), f.r.Paused)
	}
	if acts := f.step(time.Minute); hasKind(acts, ActOffer) {
		t.Fatalf("batches wait for resume: %v", kinds(acts))
	}
	r, acts, err := Resume(f.r, "alice", f.now)
	if err != nil || r.Paused || !hasKind(acts, ActRecover) {
		t.Fatalf("%v %+v", err, r)
	}
	f.r = r
	if acts := f.step(time.Second); !has(acts, ActOffer, "a") {
		t.Fatalf("batch 1 follows: %v", kinds(acts))
	}
}

func TestRetriedCanaryFailsAgain(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	r, _, _ := Retry(f.r, "c1", f.now)
	f.r = r
	f.step(time.Second)
	f.accept("c1")
	f.now = f.now.Add(time.Second)
	f.rollback("c1")
	acts := f.step(time.Second)
	if f.state("c1") != NodeFailed || f.r.Failures != 1 || !f.r.Paused || f.r.PauseReason != PauseFailure {
		t.Fatalf("c1 %v failures %d", f.state("c1"), f.r.Failures)
	}
	var alert *Action
	for i := range acts {
		if acts[i].Kind == ActAlert {
			alert = &acts[i]
		}
	}
	if alert == nil || alert.Event != "failure" || hasEvent(acts, EventPause) {
		t.Fatalf("a second failure folds into the open incident: %v", acts)
	}
	if _, _, err := Resume(f.r, "alice", f.now); err == nil {
		t.Fatal("blocked again")
	}
	if acts := f.step(time.Minute); hasKind(acts, ActOffer) {
		t.Fatalf("no automatic re-offer: %v", kinds(acts))
	}
}

func TestRetriedCanaryMarkedBadStaysFailedAndBlocksResume(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	f.n("c1").Report.Bad = []string{"0.7.0"}
	r, _, _ := Retry(f.r, "c1", f.now)
	f.r = r
	acts := f.step(time.Second)
	if hasKind(acts, ActOffer) || hasKind(acts, ActAlert) || f.state("c1") != NodeFailed || !strings.Contains(f.r.Nodes["c1"].Reason, "bad") {
		t.Fatalf("c1 %+v %v", f.r.Nodes["c1"], kinds(acts))
	}
	if f.r.Failures != 1 || !f.r.Paused {
		t.Fatalf("failures %d paused %v", f.r.Failures, f.r.Paused)
	}
	if _, _, err := Resume(f.r, "alice", f.now); err == nil {
		t.Fatal("a canary that cannot be retried still blocks resume")
	}
	if acts := f.step(time.Minute); hasKind(acts, ActOffer) {
		t.Fatalf("%v", kinds(acts))
	}
}

func TestRetryMasterWhilePausedAppliesAgain(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	f.rollback("m")
	f.step(time.Second)
	r, _, err := Retry(f.r, "master", f.now)
	if err != nil {
		t.Fatal(err)
	}
	f.r = r
	acts := f.step(time.Second)
	if !has(acts, ActApplySelf, "master") || !f.r.Paused {
		t.Fatalf("%v paused %v", kinds(acts), f.r.Paused)
	}
}

func TestRetryStateSurvivesJSON(t *testing.T) {
	f := newFx(t)
	f.failCanary()
	r, _, _ := Retry(f.r, "c1", f.now)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back Rollout
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	f.r = back
	if acts := f.step(time.Second); !has(acts, ActOffer, "c1") {
		t.Fatalf("a restarted master still re-offers the retried canary: %v", kinds(acts))
	}
}

func TestResumeWhenNotPausedIsNoOp(t *testing.T) {
	f := newFx(t)
	f.step(time.Second)
	if _, acts, _ := Resume(f.r, "alice", f.now); len(acts) != 0 {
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
