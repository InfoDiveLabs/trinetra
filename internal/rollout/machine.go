package rollout

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// Audit event names the machine emits.
const (
	EventCreate   = "fleet.rollout.create"
	EventStart    = "fleet.rollout.start"
	EventPhase    = "fleet.rollout.phase"
	EventOffer    = "fleet.rollout.offer"
	EventHealthy  = "fleet.rollout.node.healthy"
	EventFailed   = "fleet.rollout.node.failed"
	EventSkipped  = "fleet.rollout.node.skipped"
	EventDeferred = "fleet.rollout.node.deferred"
	EventPause    = "fleet.rollout.pause"
	EventResume   = "fleet.rollout.resume"
	EventAbort    = "fleet.rollout.abort"
	EventRetry    = "fleet.rollout.retry"
	EventComplete = "fleet.rollout.complete"
	EventSuper    = "fleet.rollout.superseded"
)

// PauseFailure is the pause reason the machine sets itself when a failure exceeds its budget.
const PauseFailure = "failure"

// PauseOperator is the pause reason used when an operator pauses without giving one.
const PauseOperator = "operator"

const (
	reofferInterval = 30 * time.Second
	busyBackoff     = 60 * time.Second
	selfID          = "master"
)

func cloneRollout(r Rollout) Rollout {
	if r.Nodes != nil {
		nodes := make(map[string]*NodeRecord, len(r.Nodes))
		for k, v := range r.Nodes {
			c := *v
			nodes[k] = &c
		}
		r.Nodes = nodes
	}
	if r.Self != nil {
		c := *r.Self
		r.Self = &c
	}
	return r
}

func sameVersion(a, b string) bool {
	x, err1 := update.ParseVersion(a)
	y, err2 := update.ParseVersion(b)
	return err1 == nil && err2 == nil && update.CompareVersions(x, y) == 0
}

func terminalNode(s NodeState) bool {
	return s == NodeHealthy || s == NodeFailed || s == NodeSkipped || s == NodeDeferred
}

type env struct {
	r       *Rollout
	in      Inputs
	s       Settings
	now     time.Time
	nowU    int64
	byID    map[string]*NodeInput
	acts    []Action
	grouped map[string]bool
}

// Step advances a rollout by one tick. It is pure: the input is not modified, every side
// effect is returned as an Action, and persisting the returned state must precede
// executing them.
func Step(r Rollout, in Inputs, s Settings, now time.Time) (Rollout, []Action) {
	if r.Phase.Terminal() {
		return r, nil
	}
	c := cloneRollout(r)
	e := &env{r: &c, in: in, s: s, now: now, nowU: now.Unix(), byID: map[string]*NodeInput{}, grouped: map[string]bool{}}
	for i := range in.Nodes {
		e.byID[in.Nodes[i].ID] = &in.Nodes[i]
	}
	e.run()
	return c, e.acts
}

func (e *env) emit(a Action) {
	a.RolloutID = e.r.ID
	if a.Version == "" {
		a.Version = e.r.Version
	}
	e.acts = append(e.acts, a)
}

func (e *env) audit(event, node, detail string) {
	e.emit(Action{Kind: ActAudit, Event: event, NodeID: node, Detail: detail})
}

func (e *env) name(id string) string {
	if id == selfID {
		return "master"
	}
	if n := e.byID[id]; n != nil && n.Name != "" {
		return n.Name
	}
	return id
}

func (e *env) windowOpen() bool { return e.s.Window.Open(e.now) }

func (e *env) mayOffer(retried bool) bool {
	if !e.windowOpen() {
		return false
	}
	return !e.r.Paused || retried && e.r.PauseReason == PauseFailure
}

func (e *env) run() {
	if e.r.Phase == PhaseWaiting && !e.begin() {
		return
	}
	for _, id := range e.r.Canary {
		e.grouped[id] = true
	}
	for _, b := range e.r.Batches {
		for _, id := range b {
			e.grouped[id] = true
		}
	}
	e.observe()
	phase := e.derivePhase()
	if phase != e.r.Phase {
		e.r.Phase = phase
		e.audit(EventPhase, "", string(phase))
		if phase == PhaseCatchup {
			e.complete()
		}
	}
	if !e.windowOpen() {
		return
	}
	switch phase {
	case PhaseMaster:
		e.startSelf()
	case PhaseCanary:
		e.offerGroup(0)
	case PhaseBatches:
		if !e.r.Paused {
			e.offerGroup(e.currentGroup())
		}
	case PhaseCatchup:
		if !e.r.Paused {
			e.catchup()
		}
	}
}

func (e *env) begin() bool {
	if e.r.Paused {
		return false
	}
	if !e.in.Cached {
		e.emit(Action{Kind: ActEnsureCache})
		return false
	}
	if !e.windowOpen() {
		return false
	}
	p := Plan(e.in.Release, e.in.Nodes, e.s, e.in.Holds)
	e.r.StartedAt = e.nowU
	e.r.Canary = p.Canary
	e.r.Batches = p.Batches
	e.r.Nodes = map[string]*NodeRecord{}
	planned := 0
	for _, g := range e.groups() {
		for _, id := range g {
			e.r.Nodes[id] = &NodeRecord{State: NodePending}
			planned++
		}
	}
	for id, reason := range p.Skipped {
		e.r.Nodes[id] = &NodeRecord{State: NodeSkipped, Skip: reason, Reason: string(reason)}
	}
	if p.Self.Run {
		e.r.Self = &SelfRecord{State: NodePending}
		planned++
	} else {
		e.r.Self = &SelfRecord{State: NodeSkipped, Skip: p.Self.Reason, Reason: string(p.Self.Reason)}
	}
	e.r.Phase = PhaseMaster
	e.audit(EventStart, "", fmt.Sprintf("%d nodes", planned))
	e.emit(Action{Kind: ActNotify, Event: EventStart, Detail: fmt.Sprintf("rollout to %s started (%d nodes)", e.r.Version, planned)})
	return true
}

func (e *env) groups() [][]string {
	var g [][]string
	if len(e.r.Canary) > 0 {
		g = append(g, e.r.Canary)
	}
	return append(g, e.r.Batches...)
}

func (e *env) groupDone(i int, g []string) bool {
	canary := i == 0 && len(e.r.Canary) > 0
	for _, id := range g {
		rec := e.r.Nodes[id]
		if rec != nil && (!terminalNode(rec.State) || canary && rec.State == NodeDeferred) {
			return false
		}
	}
	return true
}

func (e *env) currentGroup() int {
	for i, g := range e.groups() {
		if !e.groupDone(i, g) {
			return i
		}
	}
	return -1
}

func (e *env) derivePhase() Phase {
	if s := e.r.Self; s != nil && !terminalNode(s.State) {
		return PhaseMaster
	}
	i := e.currentGroup()
	switch {
	case i < 0:
		return PhaseCatchup
	case i == 0 && len(e.r.Canary) > 0:
		return PhaseCanary
	}
	return PhaseBatches
}

func (e *env) complete() {
	var healthy, skipped, deferred, failed int
	count := func(s NodeState) {
		switch s {
		case NodeHealthy:
			healthy++
		case NodeSkipped:
			skipped++
		case NodeDeferred:
			deferred++
		case NodeFailed:
			failed++
		}
	}
	for _, rec := range e.r.Nodes {
		count(rec.State)
	}
	if e.r.Self != nil {
		count(e.r.Self.State)
	}
	detail := fmt.Sprintf("%d updated, %d skipped, %d deferred", healthy, skipped, deferred)
	if failed > 0 {
		detail += fmt.Sprintf(", %d failed", failed)
	}
	e.audit(EventComplete, "", detail)
	e.emit(Action{Kind: ActNotify, Event: EventComplete, Detail: fmt.Sprintf("rollout to %s complete (%s)", e.r.Version, detail)})
}

func (e *env) reachable(n *NodeInput) bool {
	return n != nil && (n.Link == LinkOnline || n.Link == LinkLagging)
}

func (e *env) offerFor(rep *NodeReport) *OfferReport {
	if rep == nil || rep.Offer == nil || rep.Offer.RolloutID != e.r.ID || !sameVersion(rep.Offer.Version, e.r.Version) {
		return nil
	}
	return rep.Offer
}

func (e *env) newResult(rep *NodeReport, base int64) *ResultReport {
	if rep == nil || rep.Last == nil || !sameVersion(rep.Last.Version, e.r.Version) || rep.Last.At <= base {
		return nil
	}
	return rep.Last
}

func (e *env) pendingOurs(rep *NodeReport) bool {
	return rep != nil && rep.Pending != nil && rep.Pending.Origin == "fleet:"+e.r.ID && sameVersion(rep.Pending.Version, e.r.Version)
}

func (e *env) soakFor(id string) time.Duration {
	for _, c := range e.r.Canary {
		if c == id {
			return e.s.CanarySoak.D()
		}
	}
	return e.s.Soak.D()
}

func (e *env) observe() {
	if e.r.Self != nil {
		rec := selfToNode(e.r.Self)
		e.track(selfID, rec, e.selfInput(), e.s.Soak.D(), true)
		nodeToSelf(rec, e.r.Self)
	}
	ids := make([]string, 0, len(e.r.Nodes))
	for id := range e.r.Nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e.track(id, e.r.Nodes[id], e.byID[id], e.soakFor(id), false)
	}
}

func (e *env) selfInput() *NodeInput {
	for i := range e.in.Nodes {
		if e.in.Nodes[i].Self {
			return &e.in.Nodes[i]
		}
	}
	return nil
}

func selfToNode(s *SelfRecord) *NodeRecord {
	return &NodeRecord{State: s.State, Reason: s.Reason, Skip: s.Skip, OfferedAt: s.StartedAt, SoakSince: s.SoakSince, DoneAt: s.DoneAt, BaseAt: s.BaseAt}
}

func nodeToSelf(n *NodeRecord, s *SelfRecord) {
	s.State, s.Reason, s.SoakSince, s.DoneAt = n.State, n.Reason, n.SoakSince, n.DoneAt
}

func (e *env) fail(id string, rec *NodeRecord, reason string, class ErrorClass, self bool) {
	rec.State = NodeFailed
	rec.Reason = reason
	rec.LastClass = class
	rec.DoneAt = e.nowU
	e.r.Failures++
	e.audit(EventFailed, id, reason)
	canary := self
	for _, c := range e.r.Canary {
		if c == id {
			canary = true
		}
	}
	if !canary && e.r.Failures <= e.s.MaxFailures {
		return
	}
	detail := fmt.Sprintf("%s: %s", e.name(id), reason)
	if e.r.Paused {
		e.emit(Action{Kind: ActAlert, NodeID: id, Event: "failure", Detail: detail})
		return
	}
	e.pause(PauseFailure, "rollout")
	e.emit(Action{Kind: ActAlert, NodeID: id, Event: "paused", Detail: detail})
}

func (e *env) pause(reason, actor string) {
	e.r.Paused = true
	e.r.PauseReason = reason
	e.r.PausedBy = actor
	e.r.PausedAt = e.nowU
	e.audit(EventPause, "", reason)
	e.cancelUnstarted()
}

func (e *env) cancelUnstarted() {
	ids := make([]string, 0)
	for id, rec := range e.r.Nodes {
		if rec.State == NodeOffered {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		e.r.Nodes[id].State = NodePending
		e.emit(Action{Kind: ActCancel, NodeID: id})
	}
}

func (e *env) toApplying(rec *NodeRecord) {
	rec.State = NodeApplying
	rec.ApplyingAt = e.nowU
	if rec.OfferedAt == 0 {
		rec.OfferedAt = e.nowU
	}
}

func (e *env) toSoaking(rec *NodeRecord) {
	rec.State = NodeSoaking
	rec.SoakSince = e.nowU
}

func (e *env) timedOut(rec *NodeRecord) bool {
	return rec.OfferedAt > 0 && e.nowU-rec.OfferedAt > int64(e.s.NodeTimeout.D()/time.Second)
}

// track applies a node's latest report to its record. Every transition is derived from the
// record plus the report, so repeating a tick is harmless.
func (e *env) track(id string, rec *NodeRecord, n *NodeInput, soak time.Duration, self bool) {
	var rep *NodeReport
	if n != nil {
		rep = n.Report
	}
	if n != nil && n.Revoked && !self && (rec.State == NodePending || rec.State == NodeOffered) {
		rec.State, rec.Skip, rec.Reason = NodeSkipped, SkipRevoked, string(SkipRevoked)
		e.audit(EventSkipped, id, rec.Reason)
		e.emit(Action{Kind: ActCancel, NodeID: id})
		return
	}
	if rec.State == NodePending && !self && e.pendingOurs(rep) {
		e.toApplying(rec)
	}
	if rec.State == NodeOffered {
		e.trackOffered(id, rec, n, rep)
	}
	if rec.State == NodeApplying {
		switch res := e.newResult(rep, rec.BaseAt); {
		case res != nil && res.Outcome == "committed":
			e.toSoaking(rec)
		case res != nil && res.Outcome == "rolled_back":
			reason := "rolled back"
			if res.Detail != "" {
				reason += ": " + res.Detail
			}
			e.fail(id, rec, reason, ClassLocal, self)
		case rep != nil && rep.Pending == nil && sameVersion(rep.Running, e.r.Version):
			e.toSoaking(rec)
		case e.timedOut(rec):
			e.fail(id, rec, "timed out waiting for the update to finish", ClassLocal, self)
		}
	}
	if rec.State == NodeSoaking {
		e.trackSoak(id, rec, n, rep, soak, self)
	}
}

func (e *env) trackOffered(id string, rec *NodeRecord, n *NodeInput, rep *NodeReport) {
	if e.pendingOurs(rep) {
		e.toApplying(rec)
		return
	}
	if e.newResult(rep, rec.BaseAt) != nil {
		e.toApplying(rec)
		return
	}
	if o := e.offerFor(rep); o != nil && o.At != rec.HandledOfferAt {
		switch o.State {
		case OfferAccepted, OfferDone:
			e.toApplying(rec)
			return
		case OfferCancelled:
			rec.HandledOfferAt = o.At
			rec.State = NodePending
			return
		case OfferDeclined, OfferError:
			rec.HandledOfferAt = o.At
			e.offerError(id, rec, o, rep)
			if rec.State != NodeOffered {
				return
			}
		}
	}
	if n != nil && sameVersion(rep.runningOrEmpty(), e.r.Version) && rep.Pending == nil {
		e.toApplying(rec)
		return
	}
	switch {
	case e.timedOut(rec):
		e.fail(id, rec, "timed out waiting for the node to accept the update", ClassTransport, false)
	case e.reachable(n) && rec.RetryAt > 0 && e.nowU >= rec.RetryAt && e.mayOffer(rec.Retried):
		e.sendOffer(id, rec, rep)
	}
}

func (r *NodeReport) runningOrEmpty() string {
	if r == nil {
		return ""
	}
	return r.Running
}

func (e *env) offerError(id string, rec *NodeRecord, o *OfferReport, rep *NodeReport) {
	rec.LastClass = o.Class
	switch o.Class {
	case ClassVerify, ClassSmoke, ClassLocal:
		reason := o.Error
		if reason == "" {
			reason = string(o.Class) + " error"
		}
		e.fail(id, rec, string(o.Class)+": "+reason, o.Class, false)
	case ClassPolicy:
		if strings.Contains(o.Error, update.ErrAlreadyInstalled.Error()) || sameVersion(rep.runningOrEmpty(), e.r.Version) {
			e.toApplying(rec)
			e.toSoaking(rec)
			return
		}
		rec.State = NodeSkipped
		rec.Reason = o.Error
		if rec.Reason == "" {
			rec.Reason = "declined by policy"
		}
		e.audit(EventSkipped, id, rec.Reason)
	case ClassBusy, ClassTransport:
		rec.RetryAt = e.nowU + int64(busyBackoff/time.Second)
	default:
		e.fail(id, rec, "offer failed: "+o.Error, o.Class, false)
	}
}

func (e *env) trackSoak(id string, rec *NodeRecord, n *NodeInput, rep *NodeReport, soak time.Duration, self bool) {
	if res := e.newResult(rep, rec.BaseAt); res != nil && res.Outcome == "rolled_back" {
		e.fail(id, rec, "rolled back after commit: "+res.Detail, ClassLocal, self)
		return
	}
	if rep != nil && !sameVersion(rep.Running, e.r.Version) {
		e.fail(id, rec, "running "+rep.Running+" during soak", ClassLocal, self)
		return
	}
	link := LinkDown
	if n != nil {
		link = n.Link
	}
	switch link {
	case LinkDown:
		e.fail(id, rec, "node went down during soak", "", self)
	case LinkStale:
		rec.SoakSince = e.nowU
	default:
		if rec.SoakSince == 0 {
			rec.SoakSince = e.nowU
		}
		if e.nowU-rec.SoakSince >= int64(soak/time.Second) {
			rec.State = NodeHealthy
			rec.DoneAt = e.nowU
			e.audit(EventHealthy, id, "")
		}
	}
}

func (e *env) startSelf() {
	s := e.r.Self
	if s == nil || s.State != NodePending || !e.mayOffer(s.Retried) {
		return
	}
	if !e.in.Cached {
		e.emit(Action{Kind: ActEnsureCache})
		return
	}
	s.State = NodeApplying
	s.StartedAt = e.nowU
	if n := e.selfInput(); n != nil && n.Report != nil && n.Report.Last != nil {
		s.BaseAt = n.Report.Last.At
	}
	e.audit(EventOffer, selfID, "master")
	e.emit(Action{Kind: ActApplySelf, NodeID: selfID})
}

func (e *env) sendOffer(id string, rec *NodeRecord, rep *NodeReport) {
	rec.State = NodeOffered
	if rec.OfferedAt == 0 {
		rec.OfferedAt = e.nowU
	}
	rec.RetryAt = e.nowU + int64(reofferInterval/time.Second)
	rec.Attempts++
	if rep != nil {
		if rep.Last != nil {
			rec.BaseAt = rep.Last.At
		}
		if o := e.offerFor(rep); o != nil {
			rec.HandledOfferAt = o.At
		}
	}
	e.audit(EventOffer, id, fmt.Sprintf("attempt %d", rec.Attempts))
	e.emit(Action{Kind: ActOffer, NodeID: id})
}

func (e *env) offerGroup(i int) {
	groups := e.groups()
	if i < 0 || i >= len(groups) {
		return
	}
	if !e.in.Cached {
		e.emit(Action{Kind: ActEnsureCache})
		return
	}
	g := groups[i]
	fresh := true
	for _, id := range g {
		if rec := e.r.Nodes[id]; rec != nil && rec.State != NodePending {
			fresh = false
		}
	}
	started := false
	canaryStage := i == 0 && len(e.r.Canary) > 0
	for _, id := range g {
		rec := e.r.Nodes[id]
		if rec == nil || !(rec.State == NodePending || canaryStage && rec.State == NodeDeferred) {
			continue
		}
		if rec.State == NodePending && !e.mayOffer(rec.Retried) {
			continue
		}
		n := e.byID[id]
		if n == nil {
			rec.State, rec.Skip, rec.Reason = NodeSkipped, SkipRevoked, "node removed"
			e.audit(EventSkipped, id, rec.Reason)
			continue
		}
		if reason := Eligibility(e.in.Release, *n, e.in.Holds); reason != SkipNone {
			if reason == SkipBad && rec.Retried {
				rec.State, rec.Reason, rec.DoneAt = NodeFailed, "the node marked this version bad when it rolled it back; it cannot be offered again", e.nowU
				e.r.Failures++
				e.audit(EventFailed, id, rec.Reason)
				continue
			}
			rec.State, rec.Skip, rec.Reason = NodeSkipped, reason, string(reason)
			e.audit(EventSkipped, id, rec.Reason)
			continue
		}
		if !e.reachable(n) {
			if rec.State == NodePending {
				rec.State, rec.Reason = NodeDeferred, "offline at batch start"
				if canaryStage {
					rec.Reason = "offline: the rollout waits for this canary; hold it to go on without it, or abort"
				}
				e.audit(EventDeferred, id, rec.Reason)
			}
			continue
		}
		if rec.State == NodeDeferred {
			if !e.mayOffer(rec.Retried) {
				continue
			}
			rec.State, rec.Reason, rec.OfferedAt = NodePending, "", 0
		}
		if label := e.batchLabel(i); fresh && !started && label != "" {
			e.audit(EventPhase, "", label)
		}
		started = true
		e.sendOffer(id, rec, n.Report)
	}
}

func (e *env) batchLabel(group int) string {
	if len(e.r.Canary) > 0 {
		group--
	}
	if group < 0 {
		return ""
	}
	return fmt.Sprintf("batch %d/%d", group+1, len(e.r.Batches))
}

func (e *env) catchup() {
	for id, rec := range e.r.Nodes {
		if !e.grouped[id] && (rec.State == NodeOffered || rec.State == NodeApplying) {
			return
		}
	}
	if !e.in.Cached {
		e.emit(Action{Kind: ActEnsureCache})
		return
	}
	nodes := append([]NodeInput(nil), e.in.Nodes...)
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].ID < nodes[j].ID
	})
	pick := func(match func(*NodeRecord) bool) *NodeInput {
		for i := range nodes {
			n := &nodes[i]
			if n.Self || !e.reachable(n) || !match(e.r.Nodes[n.ID]) {
				continue
			}
			if Eligibility(e.in.Release, *n, e.in.Holds) == SkipNone {
				return n
			}
		}
		return nil
	}
	chosen := pick(func(rec *NodeRecord) bool { return rec != nil && rec.State == NodeDeferred })
	if chosen == nil {
		chosen = pick(func(rec *NodeRecord) bool {
			return rec == nil || rec.State == NodeSkipped && rec.Skip != SkipNone
		})
	}
	e.recordNewcomers(nodes)
	if chosen == nil {
		return
	}
	rec := e.r.Nodes[chosen.ID]
	if rec == nil {
		rec = &NodeRecord{}
		e.r.Nodes[chosen.ID] = rec
	}
	rec.Reason, rec.Skip, rec.OfferedAt, rec.Attempts = "", SkipNone, 0, 0
	e.sendOffer(chosen.ID, rec, chosen.Report)
}

func (e *env) recordNewcomers(nodes []NodeInput) {
	for _, n := range nodes {
		if n.Self || e.r.Nodes[n.ID] != nil {
			continue
		}
		if reason := Eligibility(e.in.Release, n, e.in.Holds); reason != SkipNone {
			e.r.Nodes[n.ID] = &NodeRecord{State: NodeSkipped, Skip: reason, Reason: string(reason)}
		}
	}
}
