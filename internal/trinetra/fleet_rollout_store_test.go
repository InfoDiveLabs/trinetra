package trinetra

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

func TestRolloutStoreMissingFileDefaults(t *testing.T) {
	s := openRolloutStore(filepath.Join(t.TempDir(), "rollout.json"))
	if err := s.Inert(); err != nil {
		t.Fatalf("Inert = %v", err)
	}
	st := s.Snapshot()
	if st.Settings.Mode != rollout.ModeManual || st.Active != nil || len(st.History) != 0 {
		t.Fatalf("defaults wrong: %+v", st)
	}
}

func TestRolloutStoreRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fleet", "rollout.json")
	s := openRolloutStore(p)
	err := s.Mutate(func(st *rolloutState) error {
		st.Pin = "0.5.6"
		st.Settings.Mode = rollout.ModeAuto
		st.Holds = rollout.Holds{"tag:db": {Reason: "freeze", By: "ops", At: 5}}
		st.Channels = map[string]ChannelRecord{"stable": {Version: "0.5.1", CheckedAt: 9}}
		st.Active = &rollout.Rollout{ID: "r1", Version: "0.5.1", Phase: rollout.PhaseCanary, Nodes: map[string]*rollout.NodeRecord{"a": {State: rollout.NodeOffered, BaseAt: 3}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := openRolloutStore(p).Snapshot()
	if got.Pin != "0.5.6" || got.Settings.Mode != rollout.ModeAuto || got.Holds["tag:db"].By != "ops" ||
		got.Channels["stable"].Version != "0.5.1" || got.Active == nil || got.Active.Nodes["a"].BaseAt != 3 {
		t.Fatalf("round trip lost data: %+v", got)
	}
}

func TestRolloutStoreHistoryCapped(t *testing.T) {
	s := openRolloutStore(filepath.Join(t.TempDir(), "rollout.json"))
	for i := 0; i < 25; i++ {
		i := i
		if err := s.Mutate(func(st *rolloutState) error {
			st.Active = &rollout.Rollout{ID: fmt.Sprintf("r%d", i), Version: "0.5.1", Phase: rollout.PhaseAborted}
			st.archiveActive(int64(i))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	st := s.Snapshot()
	if len(st.History) != rolloutHistoryCap || st.Active != nil {
		t.Fatalf("history = %d active = %v", len(st.History), st.Active)
	}
	if st.History[0].ID != "r24" || st.History[len(st.History)-1].ID != "r5" {
		t.Fatalf("history order wrong: first %s last %s", st.History[0].ID, st.History[len(st.History)-1].ID)
	}
}

func TestRolloutStoreCorruptFileIsInert(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openRolloutStore(p)
	if err := s.Inert(); !errors.Is(err, ErrRolloutStoreUnreadable) {
		t.Fatalf("Inert = %v", err)
	}
	if err := s.Mutate(func(st *rolloutState) error { st.Pin = "1.0.0"; return nil }); !errors.Is(err, ErrRolloutStoreUnreadable) {
		t.Fatalf("Mutate = %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "{not json" {
		t.Fatalf("corrupt file was overwritten: %q", b)
	}
}

func TestRolloutStoreFutureSchemaIsInert(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.json")
	if err := os.WriteFile(p, []byte(`{"schema":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := openRolloutStore(p).Inert(); !errors.Is(err, ErrRolloutStoreUnreadable) {
		t.Fatalf("Inert = %v", err)
	}
}

func TestRolloutStoreAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rollout.json")
	s := openRolloutStore(p)
	for i := 0; i < 3; i++ {
		if err := s.Mutate(func(st *rolloutState) error { st.Pin = "0.5.6"; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("leftover files: %v", ents)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
}

func TestRolloutStoreFailedMutateChangesNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.json")
	s := openRolloutStore(p)
	boom := errors.New("boom")
	if err := s.Mutate(func(st *rolloutState) error { st.Pin = "1.0.0"; return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if s.Snapshot().Pin != "" {
		t.Fatal("failed mutate leaked into state")
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("file written on failed mutate")
	}
}
