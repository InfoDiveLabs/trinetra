//go:build trinetra_testkeys

package trinetra

import (
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

// TestE2ETimerHooksInTestkeysBuild pins the trinetra_testkeys side of the update-e2e timer
// overrides.
func TestE2ETimerHooksInTestkeysBuild(t *testing.T) {
	for _, tc := range []struct {
		env        string
		wantLoop   time.Duration
		wantHealth time.Duration
	}{
		{"", 5 * time.Minute, 90 * time.Second},
		{"5s", 5 * time.Second, 5 * time.Second},
		{"250ms", 250 * time.Millisecond, 250 * time.Millisecond},
		{"bogus", 5 * time.Minute, 90 * time.Second},
		{"0s", 5 * time.Minute, 90 * time.Second},
		{"-3s", 5 * time.Minute, 90 * time.Second},
	} {
		t.Setenv("TRINETRA_E2E_UPDATE_LOOP_INTERVAL", tc.env)
		t.Setenv("TRINETRA_E2E_HEALTH_DEADLINE", tc.env)
		if got := updateLoopEvery(); got != tc.wantLoop {
			t.Errorf("env %q: updateLoopEvery() = %v, want %v", tc.env, got, tc.wantLoop)
		}
		if got := healthDeadline(); got != tc.wantHealth {
			t.Errorf("env %q: healthDeadline() = %v, want %v", tc.env, got, tc.wantHealth)
		}
	}
}

func TestE2ERolloutLimitsInTestkeysBuild(t *testing.T) {
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_SOAK", "5s")
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_NODE_TIMEOUT", "1m")
	if got := e2eRolloutLimits(); got.MinSoak != 5*time.Second || got.MinNodeTimeout != time.Minute {
		t.Fatalf("limits = %+v", got)
	}
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_SOAK", "bogus")
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_NODE_TIMEOUT", "-1m")
	if got := e2eRolloutLimits(); got != (rollout.Limits{}) {
		t.Fatalf("bad env honoured: %+v", got)
	}
}

func TestRolloutSetSettingsHonoursE2ELimits(t *testing.T) {
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_SOAK", "5s")
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_NODE_TIMEOUT", "1m")
	h := newRolloutHarness(t, nil)
	s := rollout.DefaultSettings()
	s.Soak, s.CanarySoak, s.NodeTimeout = rollout.Duration(5*time.Second), rollout.Duration(10*time.Second), rollout.Duration(time.Minute)
	if err := h.e.SetSettings(s, "op"); err != nil {
		t.Fatalf("test limits not applied: %v", err)
	}
	if got := h.store.Snapshot().Settings.Soak.D(); got != 5*time.Second {
		t.Fatalf("soak = %v", got)
	}
}

func TestE2ENoUpdateReportInTestkeysBuild(t *testing.T) {
	if e2eNoUpdateReport() {
		t.Fatal("true without the env")
	}
	t.Setenv("TRINETRA_E2E_NO_UPDATE_REPORT", "1")
	if !e2eNoUpdateReport() {
		t.Fatal("false with the env set")
	}
}
