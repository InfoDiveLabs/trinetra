package trinetra

import (
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

const blockedMsg = "canary alpha failed: retry it (trinetra fleet rollout retry alpha) and resume once it passes, or abort"

func canaryFailedRollout(t *testing.T) *alertRollout {
	t.Helper()
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Settings.BatchSize = "100%"
		st.Settings.CanarySoak = rollout.Duration(time.Second)
	})
	a := &alertRollout{rolloutHarness: h, ef: newEngineFixture(t)}
	a.wire()
	h.addNode("n1", "alpha", "canary")
	h.addNode("n2", "beta")
	h.report("n1", "0.5.0")
	h.report("n2", "0.5.0")
	r, err := h.e.Create("0.5.1", "stable", "op", false)
	if err != nil {
		t.Fatal(err)
	}
	a.id = r.ID
	h.tickAfter(time.Second)
	a.applying("n1")
	a.rollBack("n1")
	if x := h.active(); !x.Paused || x.PauseReason != rollout.PauseFailure || x.Nodes["n1"].State != rollout.NodeFailed {
		t.Fatalf("setup: %+v", x)
	}
	return a
}

func (a *alertRollout) applying(node string) {
	rep := &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.0",
		Pending: &fleet.UpdatePendingReport{Version: "0.5.1", Origin: "fleet:" + a.id}}
	a.e.Observe(node, a.now, &fleet.LiveUpdate{Update: rep})
	a.tickAfter(time.Second)
}

func (a *alertRollout) committed(node string) {
	rep := &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.1",
		Last: &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "committed", At: a.now.Unix() + 1, Origin: "fleet:" + a.id}}
	a.e.Observe(node, a.now, &fleet.LiveUpdate{Update: rep})
	a.tickAfter(2 * time.Second)
}

func TestRolloutResumeRefusedWhileCanaryFailed(t *testing.T) {
	a := canaryFailedRollout(t)
	err := a.e.Resume("op")
	if err == nil || err.Error() != blockedMsg {
		t.Fatalf("err = %v", err)
	}
	if !a.active().Paused {
		t.Fatal("a refused resume must leave the rollout paused")
	}
	api := rolloutAPIFor(a.rolloutHarness)
	if err := api.ResumeRollout("op"); err == nil || err.Error() != blockedMsg {
		t.Fatalf("api err = %v", err)
	}
	v, err := api.Rollouts()
	if err != nil || v.Active == nil || v.Active.ResumeBlocked != blockedMsg {
		t.Fatalf("view = %+v %v", v.Active, err)
	}
	if err := a.e.Abort("op"); err != nil {
		t.Fatalf("abort must always work: %v", err)
	}
}

func TestRolloutRetryCanaryWhilePausedOffersItAloneAndFailsAgainInTheSameIncident(t *testing.T) {
	a := canaryFailedRollout(t)
	if a.ef.deliveredCount() != 1 {
		t.Fatalf("delivered = %d", a.ef.deliveredCount())
	}
	before := a.offersTo("n1")
	if err := rolloutAPIFor(a.rolloutHarness).RetryRolloutNode("alpha", "op"); err != nil {
		t.Fatal(err)
	}
	a.tickAfter(time.Second)
	if a.offersTo("n1") != before+1 || a.offersTo("n2") != 0 {
		t.Fatalf("offers n1 %d (was %d) n2 %d", a.offersTo("n1"), before, a.offersTo("n2"))
	}
	if x := a.active(); !x.Paused || x.Nodes["n1"].State != rollout.NodeOffered || x.Nodes["n2"].State != rollout.NodePending {
		t.Fatalf("%+v", x)
	}
	a.applying("n1")
	a.rollBack("n1")
	a.ef.waitIdle()
	if a.active().Nodes["n1"].State != rollout.NodeFailed || a.offersTo("n2") != 0 {
		t.Fatalf("%+v", a.active())
	}
	if err := a.e.Resume("op"); err == nil {
		t.Fatal("resume must be refused again")
	}
	if incs := a.rolloutIncidents(); len(incs) != 1 || incs[0].State != "firing" || len(incs[0].Alerts) != 2 {
		t.Fatalf("a repeat failure joins the open incident: %+v", incs)
	}
}

func TestRolloutRetriedCanaryPassesThenResumeContinues(t *testing.T) {
	a := canaryFailedRollout(t)
	if err := a.e.Retry("n1", "op"); err != nil {
		t.Fatal(err)
	}
	a.tickAfter(time.Second)
	a.applying("n1")
	a.committed("n1")
	a.tickAfter(3 * time.Second)
	if x := a.active(); x.Nodes["n1"].State != rollout.NodeHealthy || !x.Paused || a.offersTo("n2") != 0 {
		t.Fatalf("%+v n2 offers %d", x, a.offersTo("n2"))
	}
	if err := a.e.Resume("op"); err != nil {
		t.Fatalf("resume after the canary passed: %v", err)
	}
	a.ef.waitIdle()
	if incs := a.rolloutIncidents(); len(incs) != 1 || incs[0].State != "resolved" {
		t.Fatalf("incidents = %+v", incs)
	}
	a.tickAfter(time.Second)
	if a.offersTo("n2") != 1 {
		t.Fatalf("batch not offered after resume: %d", a.offersTo("n2"))
	}
}

func TestRolloutResumeRefusedWhileMasterStageFailed(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.IncludeMaster = true })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	h.tickAfter(time.Second)
	if a := h.active(); a.Self == nil || a.Self.State != rollout.NodeApplying {
		t.Fatalf("setup: %+v", h.active())
	}
	h.self = &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.0",
		Last: &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "rolled_back", Detail: "boom", At: h.now.Unix() + 1}}
	h.tickAfter(2 * time.Second)
	if a := h.active(); a.Self.State != rollout.NodeFailed || !a.Paused {
		t.Fatalf("setup: %+v", a)
	}
	err := h.e.Resume("op")
	want := "master stage failed: retry it (trinetra fleet rollout retry master) and resume once it passes, or abort"
	if err == nil || err.Error() != want || !strings.Contains(err.Error(), "master") {
		t.Fatalf("err = %v", err)
	}
}
