package trinetra

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

// Fixtures in testdata/zfs are real `zpool list -Hp` / `zpool status -p` captures from
// zfsutils-linux 2.2.2 (kmod 2.4.1) on an Ubuntu 24.04 runner; pools "mir" (mirror) and
// "single" (one vdev) are file-backed, "big" is a single vdev with a scrub running.
func zfixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "zfs", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestZFSRealCaptureHealthyNeverScrubbed(t *testing.T) {
	pools := parseZpoolList(zfixture(t, "01_healthy_never_scrubbed_list.txt"))
	if len(pools) != 2 || pools[0].Name != "mir" || pools[1].Name != "single" {
		t.Fatalf("pools = %+v", pools)
	}
	want := ZPool{Name: "mir", Size: 251658240, Alloc: 105330688, Free: 146327552, FragPct: 26, CapPct: 41, Health: "ONLINE"}
	if pools[0] != want {
		t.Errorf("mir = %+v, want %+v", pools[0], want)
	}
	for n, s := range parseZpoolStatus(zfixture(t, "01_healthy_never_scrubbed_status_p.txt")) {
		if s.State != "ONLINE" || s.LastScrubUnix != 0 || s.Scrubbing() || s.Errors != "No known data errors" {
			t.Errorf("%s = %+v", n, s)
		}
	}
}

func TestZFSRealCaptureScrubbed(t *testing.T) {
	want := time.Date(2026, 12, 8, 13, 4, 30, 0, time.Local).Unix()
	for n, s := range parseZpoolStatus(zfixture(t, "02_scrubbed_status_p.txt")) {
		if s.LastScrubUnix != want {
			t.Errorf("%s LastScrubUnix = %d, want %d (%q)", n, s.LastScrubUnix, want, s.ScanLine)
		}
	}
}

func TestZFSRealCaptureScrubStates(t *testing.T) {
	inProg := parseZpoolStatus(zfixture(t, "03_scrub_in_progress_status_p.txt"))["big"]
	if !inProg.Scrubbing() || inProg.LastScrubUnix != 0 {
		t.Errorf("in progress = %+v", inProg)
	}
	paused := parseZpoolStatus(zfixture(t, "04_scrub_paused_status_p.txt"))["big"]
	if !paused.Scrubbing() || paused.LastScrubUnix != 0 {
		t.Errorf("paused = %+v", paused)
	}
	canceled := parseZpoolStatus(zfixture(t, "05_scrub_canceled_status_p.txt"))["big"]
	if canceled.Scrubbing() || canceled.LastScrubUnix != 0 || canceled.State != "ONLINE" {
		t.Errorf("canceled = %+v", canceled)
	}
}

func TestZFSRealCaptureDegradedAndResilver(t *testing.T) {
	var mir ZPool
	for _, p := range parseZpoolList(zfixture(t, "06_degraded_list.txt")) {
		if p.Name == "mir" {
			mir = p
		}
	}
	if mir.Health != "DEGRADED" {
		t.Errorf("mir = %+v", mir)
	}
	if s := parseZpoolStatus(zfixture(t, "06_degraded_status_p.txt"))["mir"]; s.State != "DEGRADED" || s.Scrubbing() {
		t.Errorf("degraded status = %+v", s)
	}
	for _, f := range []string{"07_online_resilver_status_p.txt", "08_replacing_status_p.txt"} {
		for n, s := range parseZpoolStatus(zfixture(t, f)) {
			if s.ReadErr != 0 || s.WriteErr != 0 || s.CksumErr != 0 {
				t.Errorf("%s %s: unexpected counters %+v", f, n, s)
			}
		}
	}
	if s := parseZpoolStatus(zfixture(t, "08_replacing_status_p.txt"))["mir"]; s.State != "DEGRADED" || !s.Scrubbing() {
		t.Errorf("replacing = %+v, want DEGRADED and resilvering", s)
	}
}

func TestZFSRealCaptureErrors(t *testing.T) {
	st := parseZpoolStatus(zfixture(t, "10_errors_status_p.txt"))
	mir, single := st["mir"], st["single"]
	if mir.CksumErr != 1031 || mir.ReadErr != 0 || mir.Errors != "No known data errors" {
		t.Errorf("mir = %+v, want the leaf-device cksum count (1031) surfaced", mir)
	}
	if single.CksumErr != 1881 || single.Errors != "800 data errors, use '-v' for a list" {
		t.Errorf("single = %+v", single)
	}
	if mir.State != "ONLINE" || single.State != "ONLINE" {
		t.Errorf("states: %q %q", mir.State, single.State)
	}
}

func TestZFSRealCaptureDataErrorsRaiseAnAlertEvenWhenPoolIsOnline(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.Local).Unix()
	snap := Snapshot{
		TS:        now,
		ZFSPools:  parseZpoolList(zfixture(t, "10_errors_list.txt")),
		ZFSStatus: parseZpoolStatus(zfixture(t, "10_errors_status_p.txt")),
	}
	by := zfsChecksByKey(buildSlowChecks(snap, config.Default(), nil))
	if ch, ok := by["zfs:single:errors"]; !ok || ch.Value != 1 || !ch.Critical || ch.FireMsg != "ZFS pool single has 800 data errors" {
		t.Errorf("zfs:single:errors = %+v ok=%v", ch, ok)
	}
	if ch, ok := by["zfs:mir:errors"]; !ok || ch.Value != 0 {
		t.Errorf("zfs:mir:errors = %+v ok=%v, want present and clear", ch, ok)
	}

	gone := zfsChecksByKey(buildSlowChecks(Snapshot{TS: now}, config.Default(), map[string]ActiveAlert{"zfs:single:errors": {Since: 1}}))
	if ch, ok := gone["zfs:single:errors"]; !ok || ch.Value != 0 {
		t.Errorf("recovery sweep for :errors key = %+v ok=%v", ch, ok)
	}
}
