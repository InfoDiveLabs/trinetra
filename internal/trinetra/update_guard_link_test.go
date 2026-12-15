package trinetra

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func guardLinkRun(t *testing.T, origin, role string, h *fakeHealth) (update.Result, error) {
	t.Helper()
	p, clk := guardFixture(t, update.Pending{Version: "0.5.0", From: "0.4.1", Deadline: 1090, Files: []string{"trinetra"}, Origin: origin})
	return runGuard(guardDeps{paths: p, health: h, now: clk.now, sleep: clk.sleep, restart: func() error { return nil },
		fleetRole: func() string { return role }})
}

func TestGuardLinkGate(t *testing.T) {
	healthy := func(link string, ack int64) *fakeHealth {
		return &fakeHealth{active: true, version: "0.5.0", ts: 1002, link: link, lastAck: ack}
	}
	cases := []struct {
		name   string
		origin string
		role   string
		h      *fakeHealth
		want   string
		detail string
	}{
		{"operator update ignores the link", "", config.RoleChild, healthy("retrying", 0), "committed", ""},
		{"fleet origin on a solo host ignores the link", "fleet:r1", "solo", healthy("retrying", 0), "committed", ""},
		{"linked after the restart", "fleet:r1", config.RoleChild, healthy("linked", 1005), "committed", ""},
		{"catching up counts", "fleet:r1", config.RoleChild, healthy("catching up", 1005), "committed", ""},
		{"retrying until the deadline", "fleet:r1", config.RoleChild, healthy("retrying", 0), "rolled_back", "fleet link did not reach the master"},
		{"connecting until the deadline", "fleet:r1", config.RoleChild, healthy("connecting", 0), "rolled_back", "fleet link did not reach the master"},
		{"linked but the last ack predates the restart", "fleet:r1", config.RoleChild, healthy("linked", 900), "rolled_back", "fleet link did not reach the master"},
		{"revoked", "fleet:r1", config.RoleChild, healthy("revoked", 1005), "rolled_back", "fleet link did not reach the master"},
		{"master applying itself needs no link", "fleet:r1", config.RoleMaster, healthy("", 0), "committed", ""},
		{"link status unreadable", "fleet:r1", config.RoleChild, &fakeHealth{active: true, version: "0.5.0", ts: 1002, linkErr: errors.New("boom")}, "rolled_back", "could not read the fleet link"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := guardLinkRun(t, c.origin, c.role, c.h)
			if err != nil || r.Outcome != c.want {
				t.Fatalf("r=%+v err=%v", r, err)
			}
			if c.detail != "" && !strings.Contains(r.Detail, c.detail) {
				t.Fatalf("detail %q lacks %q", r.Detail, c.detail)
			}
			if r.Origin != c.origin {
				t.Fatalf("origin %q", r.Origin)
			}
		})
	}
}

func TestGuardWithoutRoleFuncNeverGatesOnTheLink(t *testing.T) {
	p, clk := guardFixture(t, update.Pending{Version: "0.5.0", From: "0.4.1", Deadline: 1090, Files: []string{"trinetra"}, Origin: "fleet:r1"})
	h := &fakeHealth{active: true, version: "0.5.0", ts: 1002, link: "retrying"}
	r, err := runGuard(guardDeps{paths: p, health: h, now: clk.now, sleep: clk.sleep, restart: func() error { return nil }})
	if err != nil || r.Outcome != "committed" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}
