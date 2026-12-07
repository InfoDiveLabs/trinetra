package rollout

import (
	"fmt"
	"time"
)

func opEnv(r Rollout, now time.Time) *env {
	c := cloneRollout(r)
	return &env{r: &c, now: now, nowU: now.Unix(), byID: map[string]*NodeInput{}}
}

// Pause stops new offers and cancels offers the child has not acknowledged. Nodes already
// applying carry on.
func Pause(r Rollout, reason, actor string, now time.Time) (Rollout, []Action) {
	if r.Phase.Terminal() || r.Paused {
		return r, nil
	}
	e := opEnv(r, now)
	e.pause(reason, actor)
	return *e.r, e.acts
}

// Resume clears a pause and recovers the failure incident.
func Resume(r Rollout, actor string, now time.Time) (Rollout, []Action) {
	if r.Phase.Terminal() || !r.Paused {
		return r, nil
	}
	e := opEnv(r, now)
	e.r.Paused, e.r.PauseReason, e.r.PausedBy, e.r.PausedAt = false, "", "", 0
	e.audit(EventResume, "", actor)
	e.emit(Action{Kind: ActRecover, Event: EventResume})
	return *e.r, e.acts
}

// Abort ends the rollout for good, cancels unstarted offers and recovers the incident.
func Abort(r Rollout, actor string, now time.Time) (Rollout, []Action) {
	return finish(r, PhaseAborted, EventAbort, actor, now)
}

// Supersede ends a catchup rollout in favour of a newer release.
func Supersede(r Rollout, by string, now time.Time) (Rollout, []Action) {
	return finish(r, PhaseSuperseded, EventSuper, "superseded by "+by, now)
}

func finish(r Rollout, phase Phase, event, detail string, now time.Time) (Rollout, []Action) {
	if r.Phase.Terminal() {
		return r, nil
	}
	e := opEnv(r, now)
	e.cancelUnstarted()
	e.r.Phase = phase
	e.audit(event, "", detail)
	e.emit(Action{Kind: ActRecover, Event: event})
	return *e.r, e.acts
}

// Retry puts a failed node back in line. The master stage is retried under the id "master".
func Retry(r Rollout, nodeID string, now time.Time) (Rollout, []Action, error) {
	if r.Phase.Terminal() {
		return r, nil, fmt.Errorf("rollout %s is %s", r.ID, r.Phase)
	}
	e := opEnv(r, now)
	if nodeID == selfID {
		if e.r.Self == nil || e.r.Self.State != NodeFailed {
			return r, nil, fmt.Errorf("master stage has not failed")
		}
		*e.r.Self = SelfRecord{State: NodePending}
	} else {
		rec := e.r.Nodes[nodeID]
		if rec == nil || rec.State != NodeFailed {
			return r, nil, fmt.Errorf("node %q has not failed in this rollout", nodeID)
		}
		grouped := false
		for _, g := range e.groups() {
			for _, id := range g {
				grouped = grouped || id == nodeID
			}
		}
		state := NodeDeferred
		if grouped {
			state = NodePending
		}
		*rec = NodeRecord{State: state}
	}
	if e.r.Failures > 0 {
		e.r.Failures--
	}
	e.audit(EventRetry, nodeID, "")
	return *e.r, e.acts, nil
}
