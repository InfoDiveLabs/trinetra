package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

const (
	rolloutSchema     = 1
	rolloutHistoryCap = 20
)

// ErrRolloutStoreUnreadable is returned once rollout.json could not be read; the engine stays
// inert rather than overwrite it.
var ErrRolloutStoreUnreadable = errors.New("fleet: rollout.json is unreadable")

// ChannelRecord is the master's last view of a channel pointer.
type ChannelRecord struct {
	Version   string `json:"version,omitempty"`
	Issued    int64  `json:"issued,omitempty"`
	CheckedAt int64  `json:"checked_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

// RolloutSummary is a finished rollout kept in history.
type RolloutSummary struct {
	ID         string        `json:"id"`
	Version    string        `json:"version"`
	Channel    string        `json:"channel"`
	Outcome    rollout.Phase `json:"outcome"`
	CreatedBy  string        `json:"created_by,omitempty"`
	CreatedAt  int64         `json:"created_at"`
	FinishedAt int64         `json:"finished_at"`
	Healthy    int           `json:"healthy"`
	Failed     int           `json:"failed"`
	Skipped    int           `json:"skipped"`
}

// rolloutState is the whole content of fleet/rollout.json.
type rolloutState struct {
	Schema   int                      `json:"schema"`
	Settings rollout.Settings         `json:"settings"`
	Pin      string                   `json:"pin,omitempty"`
	Holds    rollout.Holds            `json:"holds,omitempty"`
	Channels map[string]ChannelRecord `json:"channels,omitempty"`
	Active   *rollout.Rollout         `json:"active,omitempty"`
	History  []RolloutSummary         `json:"history,omitempty"`
}

func defaultRolloutState() rolloutState {
	return rolloutState{Schema: rolloutSchema, Settings: rollout.DefaultSettings()}
}

func (st rolloutState) clone() rolloutState {
	b, _ := json.Marshal(st)
	out := defaultRolloutState()
	_ = json.Unmarshal(b, &out)
	return out
}

// archiveActive moves a terminal active rollout into history, newest first.
func (st *rolloutState) archiveActive(now int64) {
	r := st.Active
	if r == nil || !r.Phase.Terminal() {
		return
	}
	sum := RolloutSummary{ID: r.ID, Version: r.Version, Channel: r.Channel, Outcome: r.Phase, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, FinishedAt: now}
	count := func(s rollout.NodeState) {
		switch s {
		case rollout.NodeHealthy:
			sum.Healthy++
		case rollout.NodeFailed:
			sum.Failed++
		case rollout.NodeSkipped:
			sum.Skipped++
		}
	}
	for _, n := range r.Nodes {
		count(n.State)
	}
	if r.Self != nil {
		count(r.Self.State)
	}
	st.History = append([]RolloutSummary{sum}, st.History...)
	if len(st.History) > rolloutHistoryCap {
		st.History = st.History[:rolloutHistoryCap]
	}
	st.Active = nil
}

// rolloutStore persists the master's rollout state atomically. A file that cannot be read
// makes the store inert and is never replaced.
type rolloutStore struct {
	path  string
	mu    sync.Mutex
	st    rolloutState
	inert error
}

// openRolloutStore loads path; a missing file gives defaults, an unreadable one an inert store.
func openRolloutStore(path string) *rolloutStore {
	s := &rolloutStore{path: path, st: defaultRolloutState()}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	if err == nil {
		st := defaultRolloutState()
		if err = json.Unmarshal(b, &st); err == nil && st.Schema > rolloutSchema {
			err = fmt.Errorf("unsupported schema %d", st.Schema)
		}
		if err == nil {
			s.st = st
			return s
		}
	}
	s.inert = fmt.Errorf("%w: %v", ErrRolloutStoreUnreadable, err)
	return s
}

// Inert is non-nil when the file could not be read.
func (s *rolloutStore) Inert() error { return s.inert }

// Snapshot returns a private copy of the current state.
func (s *rolloutStore) Snapshot() rolloutState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.clone()
}

// Mutate applies fn to a copy of the state and saves it; the live state changes only if fn
// and the save both succeed.
func (s *rolloutStore) Mutate(fn func(*rolloutState) error) error {
	if s.inert != nil {
		return s.inert
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st.clone()
	if err := fn(&next); err != nil {
		return err
	}
	next.Schema = rolloutSchema
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if err := writeFileAtomicSynced(s.path, b, 0o600); err != nil {
		return err
	}
	s.st = next
	return nil
}
