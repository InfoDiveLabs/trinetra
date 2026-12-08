package trinetra

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

func TestInprocHostInfoZFSFromSnapshotWithoutRunningZpool(t *testing.T) {
	withZpool(t, true)
	snap := Snapshot{
		ZFSPools:  []ZPool{{Name: "tank", Size: 100, Alloc: 40, Free: 60, CapPct: 40, FragPct: 3, Health: "DEGRADED"}},
		ZFSStatus: map[string]ZStatus{"tank": {LastScrubUnix: 1733616000, Errors: "No known data errors"}},
	}
	api := newInprocAPI(func() Snapshot { return snap }, func() *config.Config { return config.Default() }, nil, t.TempDir(), nil, nil, nil)
	hi, err := api.HostInfo()
	if err != nil {
		t.Fatal(err)
	}
	if len(hi.ZFSPools) != 1 || hi.ZFSPools[0].Name != "tank" || hi.ZFSPools[0].Health != "DEGRADED" || hi.ZFSPools[0].LastScrubUnix != 1733616000 {
		t.Errorf("ZFSPools = %+v", hi.ZFSPools)
	}
}

func TestCollectHostInfoForNeverRunsZpool(t *testing.T) {
	withZpool(t, true)
	h := collectHostInfoFor(config.Default())
	if h.ZFSPools != nil {
		t.Errorf("collectHostInfoFor collected pools: %+v", h.ZFSPools)
	}
}
