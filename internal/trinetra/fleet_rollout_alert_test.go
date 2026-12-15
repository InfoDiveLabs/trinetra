package trinetra

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

type alertRollout struct {
	*rolloutHarness
	ef       *engineFixture
	id       string
	notified []Alert
}

func (a *alertRollout) wire() {
	a.e.d.submit = func(al Alert) { a.ef.engine.Submit(alertSource{}, al) }
	a.e.d.notify = func(al Alert) { a.notified = append(a.notified, al) }
	a.e.d.recoverIncident = a.ef.engine.RecoverRollout
	a.ef.engine.SetRolloutFold(a.e.foldReason)
}

// applyingRollout starts a rollout over n1 and n2 that are both applying the update.
func applyingRollout(t *testing.T, ids ...string) *alertRollout {
	t.Helper()
	if len(ids) == 0 {
		ids = []string{"n1", "n2"}
	}
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Settings.CanaryCount = 0
		st.Settings.BatchSize = "100%"
	})
	a := &alertRollout{rolloutHarness: h, ef: newEngineFixture(t)}
	a.wire()
	h.addNode(ids[0], "alpha")
	h.addNode(ids[1], "beta")
	h.report(ids[0], "0.5.0")
	h.report(ids[1], "0.5.0")
	r, err := h.e.Create("0.5.1", "stable", "op", false)
	if err != nil {
		t.Fatal(err)
	}
	a.id = r.ID
	h.tickAfter(time.Second)
	for _, n := range ids {
		rep := &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.0",
			Pending: &fleet.UpdatePendingReport{Version: "0.5.1", Origin: "fleet:" + r.ID}}
		h.e.Observe(n, h.now, &fleet.LiveUpdate{Update: rep})
	}
	h.tickAfter(time.Second)
	for _, n := range ids {
		if h.active().Nodes[n].State != rollout.NodeApplying {
			t.Fatalf("%s state = %s", n, h.active().Nodes[n].State)
		}
	}
	return a
}

func (a *alertRollout) rollBack(node string) {
	rep := &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.0",
		Last: &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "rolled_back", Detail: "health check failed", At: a.now.Unix() + 1, Origin: "fleet:" + a.id}}
	a.e.Observe(node, a.now, &fleet.LiveUpdate{Update: rep})
	a.tickAfter(2 * time.Second)
	a.ef.waitIdle()
}

func (a *alertRollout) rolloutIncidents() []core.Incident {
	var out []core.Incident
	for _, inc := range a.ef.incidents.List(core.IncidentFilter{}, nil) {
		for _, al := range inc.Alerts {
			if al.Key == "fleet:rollout:"+a.id {
				out = append(out, inc)
				break
			}
		}
	}
	return out
}

func TestRolloutAlertFailureRaisesOneIncidentThenAddsEvents(t *testing.T) {
	a := applyingRollout(t)
	a.rollBack("n1")
	incs := a.rolloutIncidents()
	if len(incs) != 1 || incs[0].State != "firing" || incs[0].Severity != SevCritical.String() {
		t.Fatalf("incidents = %+v", incs)
	}
	if !a.active().Paused || a.active().PauseReason != rollout.PauseFailure {
		t.Fatalf("not paused for failure: %+v", a.active())
	}
	if a.ef.deliveredCount() != 1 || !strings.Contains(a.ef.lastDelivered().Title, "paused") {
		t.Fatalf("delivered = %d %+v", a.ef.deliveredCount(), a.ef.delivered)
	}
	a.rollBack("n2")
	incs = a.rolloutIncidents()
	if len(incs) != 1 || len(incs[0].Alerts) != 2 {
		t.Fatalf("second failure opened a second incident or was lost: %+v", incs)
	}
}

func TestRolloutAlertResumeAndAbortRecover(t *testing.T) {
	for _, op := range []string{"resume", "abort"} {
		t.Run(op, func(t *testing.T) {
			a := applyingRollout(t)
			a.rollBack("n1")
			a.now = a.now.Add(time.Second)
			if op == "resume" {
				if err := a.e.Resume("op"); err != nil {
					t.Fatal(err)
				}
			} else if err := a.e.Abort("op"); err != nil {
				t.Fatal(err)
			}
			a.ef.waitIdle()
			if incs := a.rolloutIncidents(); len(incs) != 1 || incs[0].State != "resolved" {
				t.Fatalf("incidents = %+v", incs)
			}
		})
	}
}

func TestRolloutAlertOperatorPauseRaisesNoIncident(t *testing.T) {
	a := applyingRollout(t)
	if err := a.e.Pause("maintenance", "op"); err != nil {
		t.Fatal(err)
	}
	if err := a.e.Resume("op"); err != nil {
		t.Fatal(err)
	}
	a.ef.waitIdle()
	if n := len(a.ef.incidents.List(core.IncidentFilter{}, nil)); n != 0 {
		t.Fatalf("%d incidents for an operator pause", n)
	}
	if a.ef.deliveredCount() != 0 {
		t.Fatal("delivered something for an operator pause")
	}
}

func TestRolloutAlertOrphanCheckKeepsPausedFailureOpen(t *testing.T) {
	a := applyingRollout(t)
	a.rollBack("n1")
	loop := &masterLoop{rollout: a.e}
	key := "fleet:rollout:" + a.id
	if !loop.stillActive(key, fleet.Evaluation{}) {
		t.Fatal("a rollout paused for failure must keep its incident open")
	}
	if loop.stillActive("fleet:rollout:other", fleet.Evaluation{}) {
		t.Fatal("an unknown rollout is still active")
	}
	a.now = a.now.Add(time.Second)
	if err := a.e.Resume("op"); err != nil {
		t.Fatal(err)
	}
	if loop.stillActive(key, fleet.Evaluation{}) {
		t.Fatal("a resumed rollout is still active")
	}
}

func rolledBackChildAlert(firedAt int64) AlertEvent {
	return AlertEvent{Time: firedAt, FiredAt: firedAt, Key: "update:result", Severity: "critical", Kind: "fire", Source: "update", RoutedToMaster: true,
		Title: "trinetra update to 0.5.1 failed its health check and was rolled back to 0.5.0"}
}

func TestRolloutAlertFoldsChildRollbackAlert(t *testing.T) {
	a := applyingRollout(t)
	a.ef.connect("n1")
	a.ef.engine.PushLeaseNow("n1", time.Unix(500, 0))
	a.rollBack("n1")
	delivered := a.ef.deliveredCount()
	a.ef.engine.HandleChildAlert("n1", "alpha", nil, rolledBackChildAlert(1_700_000_100))
	a.ef.waitIdle()
	if a.ef.deliveredCount() != delivered {
		t.Fatalf("the child's rollback alert paged a second time: %d -> %d", delivered, a.ef.deliveredCount())
	}
	incs := a.rolloutIncidents()
	if len(incs) != 1 {
		t.Fatalf("incidents = %+v", incs)
	}
	var member *core.IncidentAlert
	for i := range incs[0].Alerts {
		if incs[0].Alerts[i].Key == "update:result" {
			member = &incs[0].Alerts[i]
		}
	}
	if member == nil || !strings.Contains(member.Suppressed, "covered by fleet rollout") {
		t.Fatalf("child alert not folded: %+v", incs[0].Alerts)
	}
	a.now = a.now.Add(time.Second)
	if err := a.e.Abort("op"); err != nil {
		t.Fatal(err)
	}
	a.ef.waitIdle()
	if incs := a.rolloutIncidents(); incs[0].State != "resolved" {
		t.Fatalf("incident did not resolve with its folded member: %+v", incs[0])
	}
}

func TestRolloutAlertFoldedChildAlertIsReceiptedSoItNeverFallsBack(t *testing.T) {
	a := applyingRollout(t)
	a.ef.connect("n1")
	a.ef.engine.PushLeaseNow("n1", time.Unix(500, 0))
	a.rollBack("n1")
	a.ef.engine.HandleChildAlert("n1", "alpha", nil, rolledBackChildAlert(1_700_000_100))
	a.ef.waitIdle()
	receipts := a.ef.framesFor("n1", "receipt")
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d, want 1: the child's fallback timer would page it again", len(receipts))
	}
	var rd receiptFrameData
	if err := json.Unmarshal(receipts[0].Data, &rd); err != nil || rd.Key != "update:result" || rd.FiredAt != 1_700_000_100 {
		t.Fatalf("receipt = %+v %v", rd, err)
	}
}

func TestRolloutAlertDoesNotFoldUnrelatedChildAlerts(t *testing.T) {
	a := applyingRollout(t)
	a.ef.connect("n1")
	a.ef.engine.PushLeaseNow("n1", time.Unix(500, 0))
	a.rollBack("n1")
	before := a.ef.deliveredCount()
	cpu := AlertEvent{Time: 1_700_000_200, FiredAt: 1_700_000_200, Key: "cpu", Severity: "critical", Kind: "fire", Source: "anomaly", RoutedToMaster: true, Title: "cpu high"}
	a.ef.engine.HandleChildAlert("n1", "alpha", nil, cpu)
	a.ef.waitIdle()
	if a.ef.deliveredCount() != before+1 {
		t.Fatal("an unrelated alert was swallowed by the rollout incident")
	}
}

func TestRolloutAlertDoesNotFoldWhenRolloutNotPaused(t *testing.T) {
	a := applyingRollout(t)
	a.ef.connect("n1")
	a.ef.engine.PushLeaseNow("n1", time.Unix(500, 0))
	a.ef.engine.HandleChildAlert("n1", "alpha", nil, rolledBackChildAlert(1_700_000_100))
	a.ef.waitIdle()
	if a.ef.deliveredCount() != 1 {
		t.Fatal("a rollback alert with no rollout incident must still page")
	}
}

func TestRolloutAlertCoversMasterOwnRollbackAlert(t *testing.T) {
	h, _ := resumedSelfStage(t, func() *fleet.UpdateReport {
		rep := selfReportFor("0.5.0")
		rep.Last = &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "rolled_back", Detail: "crash", At: 200, Origin: "fleet:r1"}
		return rep
	}())
	crit := Alert{Key: "update:result", Severity: SevCritical, Kind: "fire"}
	if !h.e.coversOwnAlert(crit) {
		t.Fatal("the master's rollback alert is not covered by its rollout incident")
	}
	if h.e.coversOwnAlert(Alert{Key: "update:result", Severity: SevInfo, Kind: "fire"}) || h.e.coversOwnAlert(Alert{Key: "update:available", Severity: SevCritical}) {
		t.Fatal("covered an unrelated alert")
	}
}

func TestRolloutAlertNotifiesStartAndCompleteWithoutIncidents(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Settings.CanaryCount = 0
		st.Settings.BatchSize = "100%"
		st.Settings.Soak = rollout.Duration(time.Minute)
		st.Settings.CanarySoak = rollout.Duration(time.Minute)
	})
	a := &alertRollout{rolloutHarness: h, ef: newEngineFixture(t)}
	a.wire()
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	r, _ := h.e.Create("0.5.1", "stable", "op", false)
	h.tickAfter(time.Second)
	h.e.Observe("n1", h.now, &fleet.LiveUpdate{Update: &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.0",
		Pending: &fleet.UpdatePendingReport{Version: "0.5.1", Origin: "fleet:" + r.ID}}})
	h.tickAfter(time.Second)
	h.e.Observe("n1", h.now, &fleet.LiveUpdate{Update: &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: "0.5.1",
		Last: &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "committed", At: h.now.Unix(), Origin: "fleet:" + r.ID}}})
	h.tickAfter(time.Second)
	h.tickAfter(2 * time.Minute)
	if len(a.notified) != 2 {
		t.Fatalf("notified = %+v", a.notified)
	}
	for _, n := range a.notified {
		if n.Severity != SevInfo || n.Kind != "fire" {
			t.Fatalf("notification %+v is not an info message", n)
		}
	}
	if !strings.Contains(a.notified[0].Title, "started") || !strings.Contains(a.notified[1].Title, "complete") {
		t.Fatalf("titles = %q / %q", a.notified[0].Title, a.notified[1].Title)
	}
	a.ef.waitIdle()
	if n := len(a.ef.incidents.List(core.IncidentFilter{}, nil)); n != 0 {
		t.Fatalf("%d incidents for a healthy rollout", n)
	}
}

func newRestartLoop(t *testing.T, h *rolloutHarness, ids ...string) (*masterLoop, *fleet.Tracker, *[]Alert) {
	t.Helper()
	h.e.d.nodes = func() []fleet.Node { return h.nodes }
	dir := t.TempDir()
	reg, err := fleet.OpenRegistry(filepath.Join(dir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	tracker := fleet.NewTracker(fleet.DefaultTrackerConfig(2 * time.Minute))
	sink := newReplicaSink(filepath.Join(dir, "nodes"), StoreOptions{}, nil)
	var got []Alert
	d, _ := testDeps(t, dir)
	loop := newMasterLoop(reg, tracker, sink, nil, d, h.now)
	loop.alert = func(a Alert) { got = append(got, a) }
	loop.rollout = h.e
	for _, id := range ids {
		if err := reg.Add(fleet.Node{ID: id, Name: id, Joined: h.now.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	tracker.Seed(ids, nil, h.now.Unix())
	return loop, tracker, &got
}

const (
	hexNodeA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexNodeB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestRolloutNoNodeDownAlertWhileApplyingRestart(t *testing.T) {
	a := applyingRollout(t, hexNodeA, hexNodeB)
	loop, tracker, got := newRestartLoop(t, a.rolloutHarness, hexNodeA, hexNodeB)
	t0 := a.now
	loop.tick(t0.Add(10 * time.Minute))
	if len(*got) != 0 {
		t.Fatalf("paged for a node restarting for its update: %+v", *got)
	}
	tracker.Seen(hexNodeA, t0.Add(11*time.Minute).Unix(), 0)
	tracker.Seen(hexNodeB, t0.Add(11*time.Minute).Unix(), 0)
	loop.tick(t0.Add(11*time.Minute + time.Second))
	a.ef.waitIdle()
	if len(*got) != 0 {
		t.Fatalf("alerts after the nodes came back: %+v", *got)
	}
}

func TestRolloutNodeDownAlertFiresAfterNodeTimeout(t *testing.T) {
	a := applyingRollout(t, hexNodeA, hexNodeB)
	loop, _, got := newRestartLoop(t, a.rolloutHarness, hexNodeA, hexNodeB)
	t0 := a.now
	loop.tick(t0.Add(10 * time.Minute))
	loop.tick(t0.Add(25 * time.Minute))
	a.ef.waitIdle()
	fired := 0
	for _, al := range *got {
		if al.Kind == "fire" && strings.HasPrefix(al.Key, "fleet:node:") {
			fired++
		}
	}
	if fired != 2 {
		t.Fatalf("down alerts after node_timeout = %d (%+v)", fired, *got)
	}
}

func TestRolloutDownAlertStillFiresForIdleNode(t *testing.T) {
	h := newRolloutHarness(t, nil)
	loop, _, got := newRestartLoop(t, h, hexNodeA)
	loop.tick(h.now.Add(10 * time.Minute))
	if len(*got) != 1 || !strings.Contains((*got)[0].Key, "fleet:node:"+hexNodeA+":down") {
		t.Fatalf("alerts = %+v", *got)
	}
}
