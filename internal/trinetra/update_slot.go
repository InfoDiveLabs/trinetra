package trinetra

import (
	"errors"
	"sync"
)

// errUpdateAlreadyRunning is returned while another apply or rollback holds the slot.
var errUpdateAlreadyRunning = errors.New("update: an update is already in progress")

var errUpdatePanicked = errors.New("update: the update panicked")

func releasing(done func(error), apply func() error) (err error) {
	err = errUpdatePanicked
	defer func() { done(err) }()
	return apply()
}

// updateSlot is the daemon's single in-flight apply/rollback slot, shared by the control
// socket, the fleet rollout agent and the master's own rollout apply.
type updateSlot struct {
	mu         sync.Mutex
	inProgress bool
	lastErr    string
}

// begin claims the slot, or returns errUpdateAlreadyRunning. The returned done releases it
// and records the operation's error (cleared on success).
func (s *updateSlot) begin() (done func(error), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inProgress {
		return nil, errUpdateAlreadyRunning
	}
	s.inProgress = true
	return func(opErr error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.inProgress = false
		if opErr != nil {
			s.lastErr = opErr.Error()
		} else {
			s.lastErr = ""
		}
	}, nil
}

// abort releases the slot without touching the recorded error, for a preflight that failed
// before any work began.
func (s *updateSlot) abort() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inProgress = false
}

// progress reports whether the slot is held and the last recorded error.
func (s *updateSlot) progress() (inProgress bool, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inProgress, s.lastErr
}
