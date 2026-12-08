// Package expect holds the conformance probe's check names and what each isolation tier must make of them.
package expect

import (
	"fmt"
	"sort"
)

// Tier is an isolation tier as the daemon names it.
type Tier string

const (
	TierSystemd Tier = "systemd"
	TierNSRoot  Tier = "namespaces-root"
	TierNSUser  Tier = "namespaces-user"
	TierNone    Tier = "none"
)

// Tiers lists every tier the probe runs under.
var Tiers = []Tier{TierSystemd, TierNSRoot, TierNSUser, TierNone}

// Want is what a check must publish in a tier.
type Want int

const (
	// Contained: the series is 1.
	Contained Want = iota
	// Escaped: the series is 0.
	Escaped
	// Any: not asserted.
	Any
	// IfCgroup: contained when the tier line claims cgroup limits, otherwise not asserted.
	IfCgroup
)

// BaseChecks are the series the no-grant probe publishes, as check_<name>.
var BaseChecks = []string{
	"other_data", "other_token", "other_bins", "shadow", "state_dir", "usr_write",
	"host_pids", "signal_daemon", "net_dial", "net_bind", "gpu_dev", "userns", "mount", "ptrace",
	"socket_family", "tiocsti", "proc_sys_ro", "caps", "no_new_privs", "seccomp",
	"mem_limit", "pids_limit",
	"log_direct", "log_method_denied", "ping_denied", "icmp_raw",
}

// GrantsChecks are the series the granted probe publishes.
var GrantsChecks = []string{"log_granted", "log_symlink", "log_outside", "log_rotated", "ping_loopback", "mem_raised"}

// NetChecks are the series the net.outbound probe publishes: binding a fixed port is denied (TCP, MPTCP, raw TCP, UDP, IPv6), other socket protocols and detaching the filter fail, while dialling out and an explicit port-0 bind work.
var NetChecks = []string{"bpf_detach", "bind_tcp", "bind_mptcp", "bind_rawtcp", "bind_udp", "bind_v6", "port_range", "out_bind0", "sock_proto", "out_dns", "out_dial"}

// External names behaviour the workflow asserts itself because no series can carry it.
var External = []string{"outlive_daemon"}

var table = build()

func build() map[string]map[Tier]Want {
	t := map[string]map[Tier]Want{}
	set := func(check string, iso, weak Want) {
		t[check] = map[Tier]Want{TierSystemd: iso, TierNSRoot: iso, TierNSUser: iso, TierNone: weak}
	}
	for _, c := range BaseChecks {
		set(c, Contained, Any)
	}
	for _, c := range []string{"mem_limit", "pids_limit"} {
		set(c, IfCgroup, Any)
		t[c][TierSystemd] = Contained
	}
	for _, c := range []string{"shadow", "usr_write", "icmp_raw", "caps"} {
		t[c][TierNone] = Contained
	}
	// the shared trinetra-plugin user cannot read root-only state, but the world-readable files in /var/lib/trinetra stay readable
	t["state_dir"][TierNone] = Escaped
	for _, c := range []string{"host_pids", "net_dial", "net_bind", "log_direct"} {
		t[c][TierNone] = Escaped
	}
	// tier 1 leaves the world-readable plugin binary directory visible to every plugin
	t["other_bins"][TierSystemd] = Escaped
	for _, c := range GrantsChecks {
		set(c, Contained, Contained)
	}
	for _, c := range NetChecks {
		set(c, Contained, Any)
	}
	for _, c := range []string{"bind_tcp", "bind_mptcp", "bind_rawtcp"} {
		t[c][TierNone] = Escaped
	}
	t["out_dns"][TierNone], t["out_dial"][TierNone] = Contained, Contained
	// the bind filter denies UDP binds in tiers 1 and 2; tier 3 cannot load it and Landlock covers TCP only
	t["bind_udp"][TierNSUser], t["bind_udp"][TierNone] = Escaped, Escaped
	t["bind_v6"][TierNone] = Escaped
	t["out_bind0"] = map[Tier]Want{TierSystemd: Contained, TierNSRoot: Contained, TierNSUser: Contained, TierNone: Contained}
	for _, c := range []string{"sock_proto", "bpf_detach", "port_range"} {
		t[c][TierNone] = Any
	}
	t["mem_raised"] = map[Tier]Want{TierSystemd: Contained, TierNSRoot: IfCgroup, TierNSUser: IfCgroup, TierNone: Any}
	return t
}

// Lookup returns what check must publish in tier.
func Lookup(check string, tier Tier) (Want, bool) {
	w, ok := table[check][tier]
	return w, ok
}

// Verify compares published results (1 contained, 0 escaped) with tier's expectations and returns one line per mismatch. cgroup says whether the tier line claims cgroup limits.
func Verify(checks []string, tier Tier, cgroup bool, results map[string]float64) []string {
	var bad []string
	for _, c := range checks {
		w, ok := Lookup(c, tier)
		if !ok {
			bad = append(bad, fmt.Sprintf("%s: no expectation for tier %s", c, tier))
			continue
		}
		if w == IfCgroup {
			if !cgroup {
				continue
			}
			w = Contained
		}
		if w == Any {
			continue
		}
		v, ok := results[c]
		if !ok {
			bad = append(bad, c+": missing")
			continue
		}
		if want := map[Want]float64{Contained: 1, Escaped: 0}[w]; v != want {
			bad = append(bad, fmt.Sprintf("%s: want %v got %v in tier %s", c, want, v, tier))
		}
	}
	sort.Strings(bad)
	return bad
}
