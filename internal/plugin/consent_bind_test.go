package plugin

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestConsentNotesBindGap(t *testing.T) {
	m := manifest.Manifest{ID: "x", Version: "1.0.0", Permissions: []manifest.Permission{manifest.PermNetOutbound}}
	perms := []manifest.Permission{manifest.PermNetOutbound}
	t.Cleanup(func() { HostBindGap = nil })
	gap := ""
	HostBindGap = func() string { return gap }
	plain := ConsentLines(m, perms)[0].Desc
	digest := ConsentDigest(m, perms, "")
	gap = "udp"
	udp := ConsentLines(m, perms)[0].Desc
	if !strings.Contains(udp, "restricts TCP listening only, so the plugin may also receive UDP traffic on a port it chooses") || strings.Contains(plain, "receive") {
		t.Fatalf("plain %q udp %q", plain, udp)
	}
	if ConsentDigest(m, perms, "") != digest {
		t.Fatalf("the udp note changed the consent digest")
	}
	gap = "all"
	all := ConsentLines(m, perms)[0].Desc
	if !strings.Contains(all, "does not restrict listening, so the plugin may also receive connections on network ports") {
		t.Fatalf("all %q", all)
	}
	if ConsentDigest(m, perms, "") != digest {
		t.Fatalf("the note changed the consent digest")
	}
	if l := ConsentLines(m, []manifest.Permission{manifest.PermNetListen})[0]; strings.Contains(l.Desc, "may also receive") {
		t.Fatalf("net.listen already says it: %q", l.Desc)
	}
	HostBindGap = nil
	if ConsentLines(m, perms)[0].Desc != plain {
		t.Fatalf("an unset hook must add nothing")
	}
}

func TestBindGapOfTierLine(t *testing.T) {
	for line, want := range map[string]string{
		"systemd":                       "",
		"namespaces-root":               "",
		"systemd (no bind restriction)": "all",
		"namespaces-user (no cgroup limits, no UDP bind restriction)": "udp",
		"namespaces-root (no cgroup limits, no bind restriction)":     "all",
		"none (opted in: plugins run unisolated)":                     "all",
		"none": "all",
		"":     "",
	} {
		if got := BindGapOfTierLine(line); got != want {
			t.Errorf("BindGapOfTierLine(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestBindGapFromCachesAndFailsOpenToAll(t *testing.T) {
	var calls atomic.Int32
	line := "systemd"
	var fail bool
	now := time.Unix(1000, 0)
	gap := bindGapFrom(func() ([]Status, error) {
		calls.Add(1)
		if fail {
			return nil, errors.New("down")
		}
		return []Status{{Isolation: line}}, nil
	}, func() time.Time { return now })
	if g := gap(); g != "" {
		t.Fatalf("systemd: %q", g)
	}
	line = "systemd (no bind restriction)"
	now = now.Add(10 * time.Second)
	if g := gap(); g != "" || calls.Load() != 1 {
		t.Fatalf("cached: %q after %d calls", g, calls.Load())
	}
	now = now.Add(21 * time.Second)
	if g := gap(); g != "all" || calls.Load() != 2 {
		t.Fatalf("refreshed: %q after %d calls", g, calls.Load())
	}
	fail = true
	now = now.Add(time.Minute)
	if g := gap(); g != "all" {
		t.Fatalf("daemon down: %q", g)
	}
	fail = false
	line = "namespaces-root (no UDP bind restriction)"
	if g := gap(); g != "udp" {
		t.Fatalf("recovered: %q", g)
	}
}
