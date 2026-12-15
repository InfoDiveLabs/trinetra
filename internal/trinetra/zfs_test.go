package trinetra

import (
	"errors"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

const zpoolListHealthy = "tank\t10737418240\t4294967296\t6442450944\t7\t40\tONLINE\n" +
	"backup\t2147483648\t2013265920\t134217728\t63\t93\tDEGRADED\n"

const zpoolListUnavail = "tank\t-\t-\t-\t-\t-\tUNAVAIL\n"

const zstatusHealthy = `  pool: tank
 state: ONLINE
  scan: scrub repaired 0B in 00:10:12 with 0 errors on Sun Dec  8 00:34:14 2024
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
	  mirror-0  ONLINE       0     0     0
	    sda     ONLINE       0     0     0
	    sdb     ONLINE       0     0     0

errors: No known data errors
`

const zstatusDegraded = `  pool: backup
 state: DEGRADED
status: One or more devices has experienced an unrecoverable error.  An
	attempt was made to correct the error.  Applications are unaffected.
action: Determine if the device needs to be replaced, and clear the errors
	using 'zpool clear' or replace the device with 'zpool replace'.
   see: https://openzfs.github.io/openzfs-docs/msg/ZFS-8000-9P
  scan: scrub repaired 128K in 01:02:03 with 0 errors on Mon Nov  4 03:00:07 2024
config:

	NAME        STATE     READ WRITE CKSUM
	backup      DEGRADED     0     0     0
	  mirror-0  DEGRADED     3     7    12
	    sdc     ONLINE       3     7    12
	    sdd     FAULTED      0     0     0  too many errors

errors: 2 data errors, use '-v' for a list
`

const zstatusDegradedPoolErrs = `  pool: backup
 state: DEGRADED
  scan: scrub repaired 0B in 00:00:01 with 0 errors on Mon Nov  4 03:00:07 2024
config:

	NAME        STATE     READ WRITE CKSUM
	backup      DEGRADED     3     7    12
	  sdc       FAULTED      3     7    12  too many errors

errors: 2 data errors, use '-v' for a list
`

const zstatusScrubbing = `  pool: tank
 state: ONLINE
  scan: scrub in progress since Sun Dec  8 02:00:01 2024
	1.20T scanned at 1.10G/s, 800G issued at 750M/s, 4.00T total
	0B repaired, 19.53% done, 01:23:45 to go
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
	  sda       ONLINE       0     0     0

errors: No known data errors
`

const zstatusNever = `  pool: tank
 state: ONLINE
  scan: none requested
config:

	NAME        STATE     READ WRITE CKSUM
	tank        ONLINE       0     0     0
	  sda       ONLINE       0     0     0

errors: No known data errors
`

const zstatusResilver = `  pool: tank
 state: DEGRADED
  scan: resilver in progress since Sun Dec  8 04:10:00 2024
	300G scanned at 400M/s, 120G issued at 150M/s, 4.00T total
	120G resilvered, 2.93% done, 07:00:00 to go
config:

	NAME             STATE     READ WRITE CKSUM
	tank             DEGRADED     0     0     0
	  mirror-0       DEGRADED     0     0     0
	    sda          ONLINE       0     0     0
	    replacing-1  DEGRADED     0     0     0
	      sdb        UNAVAIL      0     0     0
	      sdc        ONLINE       0     0     0  (resilvering)

errors: No known data errors
`

func TestParseZpoolList(t *testing.T) {
	got := parseZpoolList(zpoolListHealthy)
	if len(got) != 2 {
		t.Fatalf("got %d pools, want 2: %+v", len(got), got)
	}
	want := ZPool{Name: "tank", Size: 10737418240, Alloc: 4294967296, Free: 6442450944, FragPct: 7, CapPct: 40, Health: "ONLINE"}
	if got[0] != want {
		t.Errorf("pool 0 = %+v, want %+v", got[0], want)
	}
	if got[1].Health != "DEGRADED" || got[1].CapPct != 93 || got[1].FragPct != 63 {
		t.Errorf("pool 1 = %+v", got[1])
	}

	un := parseZpoolList(zpoolListUnavail)
	if len(un) != 1 || un[0].Health != "UNAVAIL" || un[0].Size != 0 || un[0].CapPct != 0 {
		t.Errorf("unavailable pool = %+v, want dashes read as 0", un)
	}

	if pct := parseZpoolList("tank\t100\t50\t50\t12%\t50%\tONLINE\n"); len(pct) != 1 || pct[0].FragPct != 12 || pct[0].CapPct != 50 {
		t.Errorf("percent-suffixed columns = %+v", pct)
	}
}

func TestParseZpoolListEmptyAndGarbage(t *testing.T) {
	for name, in := range map[string]string{
		"empty":      "",
		"whitespace": "\n  \n\t\n",
		"none":       "no pools available\n",
		"garbage":    "\x00\xff\xfe not a pool list\nfoo bar baz\n",
		"short":      "tank\t100\t50\n",
		"bad health": "tank\t1\t1\t1\t1\t1\tonline-ish!\n",
	} {
		if got := parseZpoolList(in); len(got) != 0 {
			t.Errorf("%s: got %+v, want no pools", name, got)
		}
	}
}

func TestParseZpoolStatusHealthy(t *testing.T) {
	m := parseZpoolStatus(zstatusHealthy)
	st, ok := m["tank"]
	if !ok || len(m) != 1 {
		t.Fatalf("map = %+v", m)
	}
	wantTime := time.Date(2024, 12, 8, 0, 34, 14, 0, time.Local).Unix()
	if st.State != "ONLINE" || st.LastScrubUnix != wantTime {
		t.Errorf("state=%q lastScrub=%d, want ONLINE %d", st.State, st.LastScrubUnix, wantTime)
	}
	if st.Errors != "No known data errors" || st.ReadErr != 0 || st.WriteErr != 0 || st.CksumErr != 0 {
		t.Errorf("errors = %+v", st)
	}
	if st.Scrubbing() {
		t.Error("healthy pool reported as scrubbing")
	}
}

func TestParseZpoolStatusDegradedWithErrors(t *testing.T) {
	m := parseZpoolStatus(zstatusDegraded + "\n" + zstatusHealthy)
	if len(m) != 2 {
		t.Fatalf("want 2 pools, got %+v", m)
	}
	st := m["backup"]
	if st.State != "DEGRADED" || st.Errors != "2 data errors, use '-v' for a list" {
		t.Errorf("backup = %+v", st)
	}
	if st.LastScrubUnix != time.Date(2024, 11, 4, 3, 0, 7, 0, time.Local).Unix() {
		t.Errorf("LastScrubUnix = %d", st.LastScrubUnix)
	}
	if st.ReadErr != 3 || st.WriteErr != 7 || st.CksumErr != 12 {
		t.Errorf("worst-device counters = %d/%d/%d, want 3/7/12", st.ReadErr, st.WriteErr, st.CksumErr)
	}
	if m["tank"].State != "ONLINE" {
		t.Errorf("second pool lost: %+v", m["tank"])
	}

	pe := parseZpoolStatus(zstatusDegradedPoolErrs)["backup"]
	if pe.ReadErr != 3 || pe.WriteErr != 7 || pe.CksumErr != 12 {
		t.Errorf("error counters = %d/%d/%d, want 3/7/12", pe.ReadErr, pe.WriteErr, pe.CksumErr)
	}
}

func TestParseZpoolStatusScrubInProgress(t *testing.T) {
	st := parseZpoolStatus(zstatusScrubbing)["tank"]
	if !st.Scrubbing() {
		t.Errorf("scrub in progress not detected: %+v", st)
	}
	if st.LastScrubUnix != 0 {
		t.Errorf("LastScrubUnix = %d, want 0 while scrubbing", st.LastScrubUnix)
	}
	if st.State != "ONLINE" {
		t.Errorf("state = %q", st.State)
	}
}

func TestParseZpoolStatusNeverScrubbed(t *testing.T) {
	st := parseZpoolStatus(zstatusNever)["tank"]
	if st.LastScrubUnix != 0 || st.Scrubbing() || st.ScanLine != "none requested" {
		t.Errorf("never scrubbed = %+v", st)
	}
}

func TestParseZpoolStatusResilvering(t *testing.T) {
	st := parseZpoolStatus(zstatusResilver)["tank"]
	if st.State != "DEGRADED" || !st.Scrubbing() || st.LastScrubUnix != 0 {
		t.Errorf("resilver = %+v", st)
	}
	if st.ReadErr != 0 || st.CksumErr != 0 {
		t.Errorf("nested vdev rows must not leak into pool counters: %+v", st)
	}
}

func TestParseZpoolStatusEmptyAndGarbage(t *testing.T) {
	for name, in := range map[string]string{
		"empty":   "",
		"none":    "no pools available\n",
		"garbage": "\x00\xff\xfe\nstate: ONLINE\nscan: scrub repaired on\nconfig:\n\tfoo bar\n",
	} {
		if m := parseZpoolStatus(in); len(m) != 0 {
			t.Errorf("%s: got %+v, want empty", name, m)
		}
	}
	truncated := parseZpoolStatus("  pool: tank\n state: ONLINE\n  scan: scrub repaired 0B in 00:00:01 with 0 errors on not a date\nconfig:\n\n\tNAME")
	if st := truncated["tank"]; st.State != "ONLINE" || st.LastScrubUnix != 0 {
		t.Errorf("truncated = %+v", st)
	}
}

func zfsFake(list, status string, calls *[]string) fakeExec {
	return fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name != "zpool" {
			return nil, errNotExist
		}
		if calls != nil {
			*calls = append(*calls, args[0])
		}
		switch args[0] {
		case "list":
			return []byte(list), nil
		case "status":
			return []byte(status), nil
		}
		return nil, errNotExist
	}}
}

func withZpool(t *testing.T, installed bool) {
	t.Helper()
	old := zpoolLookPath
	zpoolLookPath = func(string) (string, error) {
		if installed {
			return "/usr/sbin/zpool", nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(func() { zpoolLookPath = old })
}

func TestCollectSlowZFSAutoSkipsWithoutZpool(t *testing.T) {
	withZpool(t, false)
	var calls []string
	snap := collectSlow(zfsFake(zpoolListHealthy, zstatusHealthy, &calls), fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)
	if len(calls) != 0 {
		t.Errorf("zpool was run without being installed: %v", calls)
	}
	if snap.ZFSPools != nil || snap.collectorsAttempted["zfs"] {
		t.Errorf("zfs collected or attempted: %+v", snap.ZFSPools)
	}
}

func TestCollectSlowZFSAutoRunsWithZpool(t *testing.T) {
	withZpool(t, true)
	snap := collectSlow(zfsFake(zpoolListHealthy, zstatusHealthy, nil), fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)
	if len(snap.ZFSPools) != 2 || !snap.collectorsAttempted["zfs"] {
		t.Fatalf("pools = %+v attempted=%v", snap.ZFSPools, snap.collectorsAttempted)
	}
	if snap.ZFSStatus["tank"].State != "ONLINE" {
		t.Errorf("status = %+v", snap.ZFSStatus)
	}
}

func TestCollectSlowZFSDisabledAndForced(t *testing.T) {
	off := false
	c := config.Default()
	c.Collect.ZFS = &off
	withZpool(t, true)
	if snap := collectSlow(zfsFake(zpoolListHealthy, zstatusHealthy, nil), fakeFS{}, dockerAccess{}, c, nil, 0, nil, 0); snap.ZFSPools != nil {
		t.Errorf("collect.zfs=false still collected: %+v", snap.ZFSPools)
	}

	on := true
	c.Collect.ZFS = &on
	withZpool(t, false)
	if snap := collectSlow(zfsFake(zpoolListHealthy, zstatusHealthy, nil), fakeFS{}, dockerAccess{}, c, nil, 0, nil, 0); len(snap.ZFSPools) != 2 {
		t.Errorf("collect.zfs=true must skip the PATH lookup: %+v", snap.ZFSPools)
	}
}

func TestCollectSlowZFSFailureRecordsCollectorError(t *testing.T) {
	withZpool(t, true)
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) { return nil, errors.New("permission denied") }}
	snap := collectSlow(x, fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)
	if snap.CollectorErrors["zfs"] == "" || !snap.collectorsAttempted["zfs"] {
		t.Errorf("errors=%v attempted=%v", snap.CollectorErrors, snap.collectorsAttempted)
	}

	prev := &Snapshot{ZFSPools: []ZPool{{Name: "tank", Health: "ONLINE"}}}
	carryForwardFailedCollectors(prev, &snap)
	if len(snap.ZFSPools) != 1 {
		t.Errorf("failed zfs collector did not carry forward last pools: %+v", snap.ZFSPools)
	}
}

func TestCollectSlowZFSStatusFailureKeepsPools(t *testing.T) {
	withZpool(t, true)
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name == "zpool" && args[0] == "list" {
			return []byte(zpoolListHealthy), nil
		}
		return nil, errors.New("boom")
	}}
	snap := collectSlow(x, fakeFS{}, dockerAccess{}, config.Default(), nil, 0, nil, 0)
	if len(snap.ZFSPools) != 2 || snap.CollectorErrors["zfs"] != "" || snap.ZFSStatus != nil {
		t.Errorf("pools=%d errs=%v status=%v", len(snap.ZFSPools), snap.CollectorErrors, snap.ZFSStatus)
	}
}

func zfsChecksByKey(checks []Check) map[string]Check {
	m := map[string]Check{}
	for _, ch := range checks {
		m[ch.Key] = ch
	}
	return m
}

func TestBuildChecksZFSDegradedAndRecovery(t *testing.T) {
	c := config.Default()
	now := time.Date(2024, 12, 20, 0, 0, 0, 0, time.Local).Unix()
	snap := Snapshot{
		TS: now,
		ZFSPools: []ZPool{
			{Name: "tank", Health: "ONLINE", CapPct: 40},
			{Name: "backup", Health: "DEGRADED", CapPct: 95},
		},
		ZFSStatus: map[string]ZStatus{
			"tank":   {LastScrubUnix: now - 2*86400},
			"backup": {LastScrubUnix: now - 60*86400},
		},
	}
	by := zfsChecksByKey(buildSlowChecks(snap, c, map[string]ActiveAlert{}))

	if ch := by["zfs:backup"]; ch.Value != 1 || ch.FireMsg != "ZFS pool backup is DEGRADED" || ch.RecoverMsg != "ZFS pool backup is ONLINE" || !ch.Critical {
		t.Errorf("zfs:backup = %+v", ch)
	}
	if ch := by["zfs:tank"]; ch.Value != 0 {
		t.Errorf("zfs:tank = %+v, want healthy", ch)
	}
	if ch := by["zfs:backup:cap"]; ch.Value != 95 || ch.Threshold != c.Thresholds.DiskPct {
		t.Errorf("zfs:backup:cap = %+v", ch)
	}
	if ch := by["zfs:tank:cap"]; ch.Value >= ch.Threshold {
		t.Errorf("zfs:tank:cap must not breach: %+v", ch)
	}
	if ch := by["zfs:backup:scrub"]; ch.Value < 59 || ch.Threshold != 35 || ch.Critical || ch.Value < ch.Threshold {
		t.Errorf("zfs:backup:scrub = %+v, want a non-critical breach", ch)
	}
	if ch := by["zfs:tank:scrub"]; ch.Value >= ch.Threshold {
		t.Errorf("zfs:tank:scrub must not breach: %+v", ch)
	}

	active := map[string]ActiveAlert{
		"zfs:gone":       {Since: 1},
		"zfs:gone:cap":   {Since: 1},
		"zfs:gone:scrub": {Since: 1},
		"zfs:backup":     {Since: 1},
	}
	by = zfsChecksByKey(buildSlowChecks(Snapshot{TS: now, ZFSPools: []ZPool{{Name: "backup", Health: "ONLINE"}}}, c, active))
	for _, k := range []string{"zfs:gone", "zfs:gone:cap", "zfs:gone:scrub"} {
		ch, ok := by[k]
		if !ok || ch.Value != 0 || ch.HasThreshold && ch.Value >= ch.Threshold {
			t.Errorf("%s recovery check = %+v ok=%v", k, ch, ok)
		}
	}
	if by["zfs:gone"].RecoverMsg != "ZFS pool gone is ONLINE" {
		t.Errorf("RecoverMsg = %q", by["zfs:gone"].RecoverMsg)
	}
	if by["zfs:backup"].Value != 0 {
		t.Errorf("backup recovered to ONLINE but check = %+v", by["zfs:backup"])
	}
}

func TestBuildChecksZFSScrubOnlyWhenKnownAndRespectsConfig(t *testing.T) {
	c := config.Default()
	c.Collect.ZFSScrubMaxDays = 7
	now := time.Date(2024, 12, 20, 0, 0, 0, 0, time.Local).Unix()
	snap := Snapshot{
		TS:       now,
		ZFSPools: []ZPool{{Name: "a", Health: "ONLINE"}, {Name: "b", Health: "ONLINE"}, {Name: "c", Health: "ONLINE"}},
		ZFSStatus: map[string]ZStatus{
			"a": {LastScrubUnix: now - 10*86400},
			"b": {},
		},
	}
	by := zfsChecksByKey(buildSlowChecks(snap, c, nil))
	if ch := by["zfs:a:scrub"]; ch.Threshold != 7 || ch.Value < 7 {
		t.Errorf("zfs:a:scrub = %+v, want breach of 7 days", ch)
	}
	for _, k := range []string{"zfs:b:scrub", "zfs:c:scrub"} {
		if _, ok := by[k]; ok {
			t.Errorf("%s emitted without a completed scrub time", k)
		}
	}

	c.SetTarget("zfs:a", false)
	if _, ok := zfsChecksByKey(buildSlowChecks(snap, c, nil))["zfs:a"]; ok {
		t.Error("disabled target still produced a check")
	}
}

func TestZFSMetricSet(t *testing.T) {
	ms := zfsMetricSet(Snapshot{ZFSPools: []ZPool{
		{Name: "tank", Alloc: 4294967296, FragPct: 7, CapPct: 40},
		{Name: "backup", Alloc: 100, FragPct: 0, CapPct: 93},
	}})
	want := MetricSet{
		"zfs:tank:cap_pct": 40, "zfs:tank:frag_pct": 7, "zfs:tank:alloc_bytes": 4294967296,
		"zfs:backup:cap_pct": 93, "zfs:backup:frag_pct": 0, "zfs:backup:alloc_bytes": 100,
	}
	if len(ms) != len(want) {
		t.Fatalf("ms = %v", ms)
	}
	for k, v := range want {
		if got, ok := ms[k]; !ok || got != v {
			t.Errorf("%s = %v (present=%v), want %v", k, got, ok, v)
		}
	}
	if got := zfsMetricSet(Snapshot{}); len(got) != 0 {
		t.Errorf("no pools -> %v", got)
	}
}

func TestMergeSlowFieldsCarriesZFS(t *testing.T) {
	var merged Snapshot
	mergeSlowFields(&merged, Snapshot{ZFSPools: []ZPool{{Name: "tank"}}, ZFSStatus: map[string]ZStatus{"tank": {State: "ONLINE"}}})
	if len(merged.ZFSPools) != 1 || merged.ZFSStatus["tank"].State != "ONLINE" {
		t.Errorf("merged = %+v", merged)
	}
}

func TestDiscoverIncludesZFSPools(t *testing.T) {
	withZpool(t, true)
	var found bool
	for _, tg := range Discover(zfsFake(zpoolListHealthy, "", nil), fakeFS{}) {
		if tg.ID == "zfs:tank" && tg.Kind == "zfs" {
			found = true
		}
	}
	if !found {
		t.Error("zfs:tank target not discovered")
	}
	withZpool(t, false)
	for _, tg := range Discover(zfsFake(zpoolListHealthy, "", nil), fakeFS{}) {
		if tg.Kind == "zfs" {
			t.Errorf("zfs target discovered without zpool: %+v", tg)
		}
	}
}

func TestZFSConfigKeys(t *testing.T) {
	c := config.Default()
	if v, _ := c.Get("collect.zfs"); v != "auto" {
		t.Errorf("default collect.zfs = %q, want auto", v)
	}
	if v, _ := c.Get("collect.zfs_scrub_max_days"); v != "35" {
		t.Errorf("default scrub days = %q", v)
	}
	if err := c.Set("collect.zfs", "false"); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("collect.zfs"); v != "false" {
		t.Errorf("collect.zfs = %q", v)
	}
	if err := c.Set("collect.zfs", "auto"); err != nil || c.Collect.ZFS != nil {
		t.Errorf("auto must clear the setting: err=%v %v", err, c.Collect.ZFS)
	}
	if c.Set("collect.zfs", "maybe") == nil || c.Set("collect.zfs_scrub_max_days", "0") == nil {
		t.Error("invalid values accepted")
	}
}
