package trinetra

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

type panickingSource struct{}

func (panickingSource) ReleaseAsset(context.Context, string, string) (io.ReadCloser, error) {
	panic("source boom")
}

func (panickingSource) ChannelAsset(context.Context, string) (io.ReadCloser, error) {
	panic("source boom")
}

func panickingUpdater(t *testing.T) updater {
	return updater{paths: testUpdatePaths(t), keys: update.KeySet{}, x: osExec{}, now: time.Now, arch: "amd64",
		launchGuard: func() error { return nil }, src: panickingSource{}}
}

func waitPanicReleased(t *testing.T, j *errlog.Journal, component string, s *updateSlot) {
	t.Helper()
	for !hasPanicRecord(t, j, component) {
		time.Sleep(10 * time.Millisecond)
	}
	if busy, _ := s.progress(); busy {
		t.Fatal("update slot still claimed after the apply panicked")
	}
	done, err := s.begin()
	if err != nil {
		t.Fatalf("claim after the panic: %v", err)
	}
	done(nil)
}

func hasPanicRecord(t *testing.T, j *errlog.Journal, component string) bool {
	for _, r := range flushedRecords(t, j) {
		if r.Component == component && r.Stack != "" {
			return true
		}
	}
	return false
}

func TestUpdateApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	_, j := withJournal(t)
	slot := &updateSlot{}
	api := &inprocAPI{getCfg: func() *config.Config { return config.Default() }, updates: slot,
		newUpdaterFn: func(*config.Config) updater { return panickingUpdater(t) }}
	if err := api.UpdateApply(context.Background(), "9.9.9"); err != nil {
		t.Fatal(err)
	}
	waitPanicReleased(t, j, "update:apply", slot)
}

func TestMasterRolloutApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	_, j := withJournal(t)
	slot := &updateSlot{}
	if err := startSelfApply(slot, panickingUpdater(t), config.Default(), applyOptions{Version: "9.9.9"}, funcLog(t.Logf)); err != nil {
		t.Fatal(err)
	}
	waitPanicReleased(t, j, "rollout:apply", slot)
}

func TestRolloutAgentApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	_, j := withJournal(t)
	f := newAgentFixture(t)
	f.onApply = func(context.Context) { panic("agent boom") }
	f.offer("r1", "0.6.0", f.now.Add(time.Hour).Unix())
	waitPanicReleased(t, j, "rollout:agent", f.slot)
}
