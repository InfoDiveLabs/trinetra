package trinetra

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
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

func waitSlotFree(t *testing.T, s *updateSlot) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if done, err := s.begin(); err == nil {
			done(nil)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("update slot still claimed after the apply panicked")
}

func TestUpdateApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	withJournal(t)
	slot := &updateSlot{}
	api := &inprocAPI{getCfg: func() *config.Config { return config.Default() }, updates: slot,
		newUpdaterFn: func(*config.Config) updater { return panickingUpdater(t) }}
	if err := api.UpdateApply(context.Background(), "9.9.9"); err != nil {
		t.Fatal(err)
	}
	waitSlotFree(t, slot)
}

func TestMasterRolloutApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	withJournal(t)
	slot := &updateSlot{}
	if err := startSelfApply(slot, panickingUpdater(t), config.Default(), applyOptions{Version: "9.9.9"}, funcLog(t.Logf)); err != nil {
		t.Fatal(err)
	}
	waitSlotFree(t, slot)
}

func TestRolloutAgentApplyPanicReleasesSlot(t *testing.T) {
	initTestSafego()
	withJournal(t)
	f := newAgentFixture(t)
	f.onApply = func(context.Context) { panic("agent boom") }
	f.offer("r1", "0.6.0", f.now.Add(time.Hour).Unix())
	waitSlotFree(t, f.slot)
}
