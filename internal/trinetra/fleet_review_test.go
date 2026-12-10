package trinetra

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
)

func TestMasterTickPanicReleasesLock(t *testing.T) {
	dir := t.TempDir()
	d, _ := testDeps(t, dir)
	reg, _ := fleet.OpenRegistry(filepath.Join(dir, "registry.json"))
	tracker := fleet.NewTracker(fleet.DefaultTrackerConfig(2 * time.Minute))
	sink := newReplicaSink(filepath.Join(dir, "nodes"), StoreOptions{}, nil)
	now := time.Now()
	loop := newMasterLoop(reg, tracker, sink, nil, d, now)
	id, _ := fleet.NewNodeID()
	if err := reg.Add(fleet.Node{ID: id, Name: "web-1", Joined: now.Unix()}); err != nil {
		t.Fatal(err)
	}
	alerter := loop.alerter
	loop.alerter = nil
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("tick did not panic")
			}
		}()
		loop.tick(now)
	}()
	loop.alerter = alerter
	done := make(chan error, 1)
	go func() {
		loop.tick(now.Add(masterTickInterval))
		done <- loop.remove(id, now)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("remove: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the next tick or remove blocked on the master loop lock")
	}
}

func TestRolloutAgentApplyPanicMarksError(t *testing.T) {
	initTestSafego()
	_, j := withJournal(t)
	f := newAgentFixture(t)
	f.onApply = func(context.Context) { panic("agent boom") }
	f.offer("r1", "0.6.0", f.future())
	for !hasPanicRecord(t, j, "rollout:agent") {
		time.Sleep(10 * time.Millisecond)
	}
	if r := f.a.Report(); r == nil || r.State != "error" || r.Error == "" {
		t.Fatalf("report = %+v", r)
	}
}

func TestRolloutAgentCancelledApplyIsNotAnError(t *testing.T) {
	f := newAgentFixture(t)
	l, lines := errlogtest.New(t)
	f.a.d.log = l
	f.result = context.Canceled
	f.offer("r1", "0.6.0", f.future())
	f.waitState("cancelled")
	for _, ln := range lines() {
		if ln.Level == "ERROR" {
			t.Fatalf("cancelled apply logged at ERROR: %q", ln.Msg)
		}
	}
	if len(lines()) == 0 {
		t.Fatal("cancelled apply not logged")
	}
}
