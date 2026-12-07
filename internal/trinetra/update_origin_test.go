package trinetra

import (
	"context"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func TestApplyRecordsOrigin(t *testing.T) {
	p := testUpdatePaths(t)
	src := signedRelease(t, "0.5.0", map[string][]byte{
		"trinetra-linux-amd64":     []byte("NEW-core"),
		"trinetra-web-linux-amd64": []byte("NEW-web"),
	})
	u := updater{paths: p, keys: testKeys(), x: fakeVersionExec("0.5.0"), now: func() time.Time { return time.Unix(1000, 0) },
		arch: "amd64", running: mustVer("0.4.1"), launchGuard: func() error { return nil }, src: src}
	if _, err := u.apply(context.Background(), config.Default(), applyOptions{Version: "0.5.0", Origin: "fleet:r1"}); err != nil {
		t.Fatal(err)
	}
	st, _ := update.LoadState(p.dir())
	if st.Pending == nil || st.Pending.Origin != "fleet:r1" {
		t.Fatalf("pending = %+v", st.Pending)
	}
}

func TestSwapInCarriesPlanOrigin(t *testing.T) {
	p := testUpdatePaths(t)
	plan := twoBinaryPlan(t, p)
	plan.Origin = "fleet:r9"
	if err := swapIn(p, plan, time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	st, _ := update.LoadState(p.dir())
	if st.Pending == nil || st.Pending.Origin != "fleet:r9" {
		t.Fatalf("pending = %+v", st.Pending)
	}
}

func TestGuardCommitCarriesOrigin(t *testing.T) {
	p, clk := guardFixture(t, update.Pending{Version: "0.5.0", From: "0.4.1", Deadline: 1090, Files: []string{"trinetra"}, Origin: "fleet:r1"})
	h := &fakeHealth{active: true, version: "v0.5.0", ts: 1002}
	r, err := runGuard(guardDeps{paths: p, health: h, now: clk.now, sleep: clk.sleep, restart: func() error { return nil }})
	if err != nil || r.Outcome != "committed" || r.Origin != "fleet:r1" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	st, _ := update.LoadState(p.dir())
	if st.Last == nil || st.Last.Origin != "fleet:r1" {
		t.Fatalf("persisted last = %+v", st.Last)
	}
}

func TestGuardRollbackCarriesOrigin(t *testing.T) {
	p, clk := guardFixture(t, update.Pending{Version: "0.5.0", From: "0.4.1", Deadline: 1090, Files: []string{"trinetra"}, Origin: "fleet:r1"})
	h := &fakeHealth{active: false, version: "0.5.0", ts: 1002}
	r, err := runGuard(guardDeps{paths: p, health: h, now: clk.now, sleep: clk.sleep, restart: func() error { return nil }})
	if err != nil || r.Outcome != "rolled_back" || r.Origin != "fleet:r1" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	st, _ := update.LoadState(p.dir())
	if st.Last == nil || st.Last.Origin != "fleet:r1" {
		t.Fatalf("persisted last = %+v", st.Last)
	}
}

func TestInterruptedSwapCarriesOrigin(t *testing.T) {
	p := testUpdatePaths(t)
	plan := twoBinaryPlan(t, p)
	plan.Origin = "fleet:r2"
	crashMidSwap(t, p, plan)
	clk := &fakeClock{t: time.Unix(5000, 0)}
	r, err := runGuard(guardDeps{paths: p, health: &fakeHealth{active: true, version: "0.5.0", ts: 9999},
		now: clk.now, sleep: clk.sleep, restart: func() error { return nil }})
	if err != nil || r.Outcome != "rolled_back" || r.Origin != "fleet:r2" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	st, _ := update.LoadState(p.dir())
	if st.Last == nil || st.Last.Origin != "fleet:r2" {
		t.Fatalf("persisted last = %+v", st.Last)
	}
}
