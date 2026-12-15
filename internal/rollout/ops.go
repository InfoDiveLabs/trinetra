package rollout

import (
	"fmt"
	"slices"
	"strings"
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

// Resume clears a pause and recovers the failure incident. It refuses while a canary node or
// the master stage is failed.
func Resume(r Rollout, actor string, now time.Time) (Rollout, []Action, error) {
	if r.Phase.Terminal() || !r.Paused {
		return r, nil, nil
	}
	if b := ResumeBlock(r); b != nil {
		return r, nil, b
	}
	e := opEnv(r, now)
	e.r.Paused, e.r.PauseReason, e.r.PausedBy, e.r.PausedAt = false, "", "", 0
	e.audit(EventResume, "", actor)
	e.emit(Action{Kind: ActRecover, Event: EventResume})
	return *e.r, e.acts, nil
}

// ResumeBlockedError is Resume's refusal while a canary node or the master stage is failed.
type ResumeBlockedError struct {
	Nodes  []string
	Master bool
}

func (e *ResumeBlockedError) Error() string { return e.Message(func(id string) string { return id }) }

// Message words the refusal with display names for the failed nodes.
func (e *ResumeBlockedError) Message(name func(string) string) string {
	var subjects, targets []string
	if e.Master {
		subjects = append(subjects, "master stage")
		targets = append(targets, selfID)
	}
	if len(e.Nodes) > 0 {
		names := make([]string, len(e.Nodes))
		for i, id := range e.Nodes {
			names[i] = name(id)
		}
		label := "canary "
		if len(names) > 1 {
			label = "canaries "
		}
		subjects = append(subjects, label+strings.Join(names, ", "))
		targets = append(targets, names...)
	}
	retry, passes := "retry it (trinetra fleet rollout retry "+targets[0]+")", "it passes"
	if len(targets) > 1 {
		retry, passes = "retry each (trinetra fleet rollout retry <node>)", "they pass"
	}
	return strings.Join(subjects, " and ") + " failed: " + retry + " and resume once " + passes + ", or abort"
}

// ResumeBlock reports the failed canary nodes and master stage that keep a rollout from resuming.
func ResumeBlock(r Rollout) *ResumeBlockedError {
	b := &ResumeBlockedError{Master: r.Self != nil && r.Self.State == NodeFailed}
	for _, id := range r.Canary {
		if rec := r.Nodes[id]; rec != nil && rec.State == NodeFailed {
			b.Nodes = append(b.Nodes, id)
		}
	}
	if !b.Master && len(b.Nodes) == 0 {
		return nil
	}
	return b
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

// Retry puts a failed node back in line; a retried canary node or master stage is offered again even while the rollout is paused for failure. The master stage is retried under the id "master".
func Retry(r Rollout, nodeID string, now time.Time) (Rollout, []Action, error) {
	if r.Phase.Terminal() {
		return r, nil, fmt.Errorf("rollout %s is %s", r.ID, r.Phase)
	}
	e := opEnv(r, now)
	if nodeID == selfID {
		if e.r.Self == nil || e.r.Self.State != NodeFailed {
			return r, nil, fmt.Errorf("master stage has not failed")
		}
		*e.r.Self = SelfRecord{State: NodePending, Retried: true}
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
		*rec = NodeRecord{State: state, Retried: slices.Contains(e.r.Canary, nodeID)}
	}
	if e.r.Failures > 0 {
		e.r.Failures--
	}
	e.audit(EventRetry, nodeID, "")
	return *e.r, e.acts, nil
}
