package trinetra

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

func TestBuildMonitoringViewPausedAndStatsFlag(t *testing.T) {
	snap := Snapshot{Containers: map[string]string{"web": "running", "db": "running"}}
	cfg := config.Default()
	cfg.SetTarget("docker:db", false)

	v := buildMonitoringView(snap, cfg)
	if !v.ContainerStatsEnabled {
		t.Errorf("ContainerStatsEnabled = false, want true by default")
	}
	paused := map[string]bool{}
	for _, c := range v.Containers {
		paused[c.Name] = c.Paused
	}
	if paused["db"] != true || paused["web"] != false {
		t.Errorf("paused = %v, want db only", paused)
	}

	off := false
	cfg.Collect.ContainerStats = &off
	if buildMonitoringView(snap, cfg).ContainerStatsEnabled {
		t.Errorf("ContainerStatsEnabled = true with collect.container_stats off")
	}
}
