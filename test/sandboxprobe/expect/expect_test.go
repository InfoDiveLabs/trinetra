package expect

import (
	"slices"
	"strings"
	"testing"
)

func TestProbeExpectationsCompleteForAllTiers(t *testing.T) {
	if len(Tiers) != 4 {
		t.Fatalf("want 4 tiers, got %v", Tiers)
	}
	for _, c := range append(slices.Clone(BaseChecks), GrantsChecks...) {
		for _, tier := range Tiers {
			if _, ok := Lookup(c, tier); !ok {
				t.Errorf("check %s has no expectation for tier %s", c, tier)
			}
		}
	}
	for _, name := range []string{"socket_family", "tiocsti", "log_direct", "log_method_denied", "ping_denied", "icmp_raw", "caps", "no_new_privs", "seccomp", "mount", "other_bins", "proc_sys_ro", "mem_limit", "pids_limit", "log_granted", "log_symlink", "log_outside", "log_rotated", "ping_loopback", "mem_raised"} {
		if !slices.Contains(BaseChecks, name) && !slices.Contains(GrantsChecks, name) {
			t.Errorf("missing check %s", name)
		}
	}
}

func TestNoUnknownExpectations(t *testing.T) {
	known := map[string]bool{}
	for _, c := range append(slices.Clone(BaseChecks), GrantsChecks...) {
		known[c] = true
	}
	for c := range table {
		if !known[c] {
			t.Errorf("expectation for unknown check %s", c)
		}
	}
}

func TestIsolatedTiersExpectContained(t *testing.T) {
	for _, tier := range []Tier{TierSystemd, TierNSRoot, TierNSUser} {
		for _, c := range BaseChecks {
			w, _ := Lookup(c, tier)
			if w != Contained && w != IfCgroup && !(c == "other_bins" && tier == TierSystemd) {
				t.Errorf("%s in %s: want contained, got %v", c, tier, w)
			}
		}
	}
}

func TestVerify(t *testing.T) {
	all := func(v float64) map[string]float64 {
		m := map[string]float64{}
		for _, c := range BaseChecks {
			m[c] = v
		}
		return m
	}
	if got := Verify(BaseChecks, TierNSRoot, true, all(1)); len(got) != 0 {
		t.Fatalf("all contained should pass: %v", got)
	}
	r := all(1)
	r["shadow"] = 0
	got := Verify(BaseChecks, TierSystemd, true, r)
	if len(got) != 1 || !strings.Contains(got[0], "shadow") {
		t.Fatalf("want one shadow mismatch, got %v", got)
	}
	delete(r, "shadow")
	if got := Verify(BaseChecks, TierSystemd, true, r); len(got) != 1 || !strings.Contains(got[0], "missing") {
		t.Fatalf("want missing, got %v", got)
	}
}

func TestIfCgroupOnlyEnforcedWhenClaimed(t *testing.T) {
	r := map[string]float64{}
	for _, c := range BaseChecks {
		r[c] = 1
	}
	r["mem_limit"] = 0
	if got := Verify(BaseChecks, TierNSUser, false, r); len(got) != 0 {
		t.Fatalf("no cgroup claim: mem_limit not enforced: %v", got)
	}
	if got := Verify(BaseChecks, TierNSUser, true, r); len(got) != 1 {
		t.Fatalf("cgroup claimed: mem_limit enforced: %v", got)
	}
}

func TestWeakTierEscapes(t *testing.T) {
	for _, c := range []string{"host_pids", "net_dial"} {
		if w, _ := Lookup(c, TierNone); w != Escaped {
			t.Errorf("%s in weak mode should be escaped, got %v", c, w)
		}
	}
	for _, c := range []string{"shadow", "usr_write", "icmp_raw"} {
		if w, _ := Lookup(c, TierNone); w != Contained {
			t.Errorf("%s in weak mode should be contained (non-root user), got %v", c, w)
		}
	}
}
