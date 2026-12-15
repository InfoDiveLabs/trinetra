package trinetra

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

func rolloutAPIFor(h *rolloutHarness) core.RolloutAPI {
	m := &masterState{rollout: h.e, getCfg: config.Default}
	return fleetAPIImpl{&fleetProvider{role: config.RoleMaster, master: m}}
}

func TestRolloutAPIOnNonMasterIsNotMaster(t *testing.T) {
	var api core.RolloutAPI = fleetAPIImpl{&fleetProvider{role: config.RoleChild}}
	if _, err := api.Rollouts(); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("Rollouts: %v", err)
	}
	if _, err := api.CheckReleases(context.Background(), "a"); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("CheckReleases: %v", err)
	}
	if _, err := api.StartRollout(core.RolloutSpec{}, "a"); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("StartRollout: %v", err)
	}
	for _, err := range []error{api.PauseRollout("", "a"), api.ResumeRollout("a"), api.AbortRollout("a"), api.RetryRolloutNode("n", "a"),
		api.SetRolloutSettings(core.RolloutSettings{}, "a"), api.PinRelease("", "a"), api.HoldNode("n", "", "a", true)} {
		if !errors.Is(err, core.ErrNotMaster) {
			t.Fatalf("err = %v", err)
		}
	}
	if _, err := api.ImportRelease("/x", "a"); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("ImportRelease: %v", err)
	}
}

func TestRolloutAPIPin(t *testing.T) {
	h := newRolloutHarness(t, nil)
	api := rolloutAPIFor(h)
	if err := api.PinRelease("v0.5.6", "op"); err != nil {
		t.Fatal(err)
	}
	if got := h.store.Snapshot().Pin; got != "0.5.6" {
		t.Fatalf("pin = %q", got)
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), "fleet.rollout.pin|pin|0.5.6") {
		t.Fatalf("audits = %v", h.audits)
	}
	if err := api.PinRelease("nonsense", "op"); err == nil {
		t.Fatal("bad pin accepted")
	}
	if err := api.PinRelease("", "op"); err != nil || h.store.Snapshot().Pin != "" {
		t.Fatalf("unpin: %v pin=%q", err, h.store.Snapshot().Pin)
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), "fleet.rollout.unpin|pin") {
		t.Fatalf("audits = %v", h.audits)
	}
}

func TestRolloutAPIHolds(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	api := rolloutAPIFor(h)
	if err := api.HoldNode("alpha", "freeze", "op", true); err != nil {
		t.Fatal(err)
	}
	if err := api.HoldNode("tag:db", "", "op", true); err != nil {
		t.Fatal(err)
	}
	holds := h.store.Snapshot().Holds
	if holds["n1"].Reason != "freeze" || holds["n1"].By != "op" || holds["n1"].At == 0 {
		t.Fatalf("holds = %+v", holds)
	}
	if _, ok := holds["tag:db"]; !ok {
		t.Fatalf("holds = %+v", holds)
	}
	if err := api.HoldNode("ghost", "", "op", true); !errors.Is(err, core.ErrNoSuchNode) {
		t.Fatalf("unknown node: %v", err)
	}
	if err := api.HoldNode("tag:Bad Tag", "", "op", true); err == nil {
		t.Fatal("invalid tag accepted")
	}
	if err := api.HoldNode("master", "", "op", true); err == nil {
		t.Fatal("holding the master accepted")
	}
	if err := api.HoldNode("n1", "", "op", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.Snapshot().Holds["n1"]; ok {
		t.Fatal("hold not released")
	}
	if err := api.HoldNode("tag:nope", "", "op", false); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("releasing a missing hold: %v", err)
	}
	joined := strings.Join(h.audits, "\n")
	if !strings.Contains(joined, "fleet.rollout.hold|n1|") || !strings.Contains(joined, "fleet.rollout.release|n1|") {
		t.Fatalf("audits = %v", h.audits)
	}
}

func TestRolloutAPISettingsRoundTrip(t *testing.T) {
	h := newRolloutHarness(t, nil)
	api := rolloutAPIFor(h)
	v, err := api.Rollouts()
	if err != nil {
		t.Fatal(err)
	}
	s := v.Settings
	if s.Mode != rollout.ModeManual || s.BatchSize != "25%" || s.SoakSec != 600 || s.CanarySoakSec != 1800 || s.NodeTimeoutSec != 1200 {
		t.Fatalf("settings view = %+v", s)
	}
	s.Mode, s.BatchSize, s.Window = rollout.ModeAuto, "3", core.RolloutWindow{From: "01:00", To: "05:00", TZ: "UTC"}
	if err := api.SetRolloutSettings(s, "op"); err != nil {
		t.Fatal(err)
	}
	got := h.store.Snapshot().Settings
	if got.Mode != rollout.ModeAuto || got.BatchSize != "3" || got.Window.From != "01:00" || got.Soak.D() != 10*time.Minute {
		t.Fatalf("stored = %+v", got)
	}
	s.BatchSize = "0"
	if err := api.SetRolloutSettings(s, "op"); err == nil {
		t.Fatal("invalid settings accepted")
	}
}

func TestRolloutAPIStartResolvesVersionAndChannel(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Channels = map[string]ChannelRecord{"stable": {Version: "0.5.1", CheckedAt: 1}, "beta": {Version: "0.6.0-beta.1", CheckedAt: 1}}
	})
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	api := rolloutAPIFor(h)
	if _, err := api.StartRollout(core.RolloutSpec{Version: "0.4.0"}, "op"); err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("version without pointer or channel: %v", err)
	}
	rv, err := api.StartRollout(core.RolloutSpec{}, "op")
	if err != nil || rv.Version != "0.6.0-beta.1" || rv.Channel != "beta" || rv.Phase != "waiting" {
		t.Fatalf("latest: %+v %v", rv, err)
	}
	if err := api.AbortRollout("op"); err != nil {
		t.Fatal(err)
	}
	rv, err = api.StartRollout(core.RolloutSpec{Version: "v0.5.1"}, "op")
	if err != nil || rv.Version != "0.5.1" || rv.Channel != "stable" {
		t.Fatalf("by pointer: %+v %v", rv, err)
	}
	if err := api.AbortRollout("op"); err != nil {
		t.Fatal(err)
	}
	rv, err = api.StartRollout(core.RolloutSpec{Version: "0.4.0", Channel: "stable"}, "op")
	if err != nil || rv.Version != "0.4.0" || rv.Channel != "stable" {
		t.Fatalf("explicit channel: %+v %v", rv, err)
	}
	if _, err := api.StartRollout(core.RolloutSpec{Version: "0.4.1", Channel: "nightly"}, "op"); err == nil {
		t.Fatal("bad channel accepted")
	}
}

func TestRolloutAPIStartWithNothingAvailable(t *testing.T) {
	h := newRolloutHarness(t, nil)
	if _, err := rolloutAPIFor(h).StartRollout(core.RolloutSpec{}, "op"); err == nil || !strings.Contains(err.Error(), "no release") {
		t.Fatalf("err = %v", err)
	}
}

func TestRolloutAPIControlsAndRetryByName(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	api := rolloutAPIFor(h)
	if err := api.PauseRollout("x", "op"); err == nil {
		t.Fatal("pause without a rollout succeeded")
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	if err := api.PauseRollout("because", "op"); err != nil {
		t.Fatal(err)
	}
	if a := h.active(); !a.Paused || a.PausedBy != "op" {
		t.Fatalf("active = %+v", a)
	}
	if err := api.ResumeRollout("op"); err != nil || h.active().Paused {
		t.Fatalf("resume: %v", err)
	}
	if err := api.RetryRolloutNode("ghost", "op"); !errors.Is(err, core.ErrNoSuchNode) {
		t.Fatalf("retry unknown: %v", err)
	}
}

func TestRolloutAPIViewListsEveryNodeAndState(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Holds = rollout.Holds{"n3": {Reason: "freeze", By: "op", At: 5}}
		st.Pin = "0.5.6"
		st.Channels = map[string]ChannelRecord{"stable": {Version: "0.5.1", CheckedAt: 10}}
		st.History = []RolloutSummary{{ID: "old", Version: "0.5.0", Channel: "stable", Outcome: rollout.PhaseSuperseded, Healthy: 2}}
	})
	h.addNode("n1", "alpha", "canary")
	h.addNode("n2", "beta")
	h.addNode("n3", "gamma")
	h.addNode("n4", "delta")
	h.states["n4"] = "down"
	h.report("n1", "0.5.0")
	h.report("n2", "0.5.0")
	h.report("n3", "0.5.0")
	api := rolloutAPIFor(h)
	v, err := api.Rollouts()
	if err != nil {
		t.Fatal(err)
	}
	if v.Pin != "0.5.6" || v.Available != "0.5.1" || v.AvailableCh != "stable" || len(v.Channels) != 1 || len(v.History) != 1 || len(v.Holds) != 1 || v.Holds[0].Target != "n3" {
		t.Fatalf("view = %+v", v)
	}
	if v.Active != nil || !v.WindowOpen {
		t.Fatalf("active/window = %+v %v", v.Active, v.WindowOpen)
	}
	byID := map[string]core.RolloutNodeView{}
	for _, n := range v.Nodes {
		byID[n.ID] = n
	}
	if len(byID) != 5 || !byID["master"].Self {
		t.Fatalf("nodes = %+v", v.Nodes)
	}
	if byID["n3"].Skip != string(rollout.SkipHeld) || !byID["n3"].Held || byID["n4"].Skip != string(rollout.SkipUnsupported) || byID["n4"].Reported {
		t.Fatalf("skips: n3=%+v n4=%+v", byID["n3"], byID["n4"])
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	v, _ = api.Rollouts()
	if v.Active == nil || v.Active.Version != "0.5.1" || v.Active.Total == 0 {
		t.Fatalf("active = %+v", v.Active)
	}
	for _, n := range v.Nodes {
		byID[n.ID] = n
	}
	if byID["n1"].State != string(rollout.NodeOffered) || byID["n1"].Group != "canary" || byID["n1"].OfferedAt == 0 {
		t.Fatalf("n1 = %+v", byID["n1"])
	}
	if byID["n3"].State != string(rollout.NodeSkipped) || byID["n3"].Skip != string(rollout.SkipHeld) {
		t.Fatalf("n3 = %+v", byID["n3"])
	}
}

func TestRolloutAPIInertStoreIsReported(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.store.inert = ErrRolloutStoreUnreadable
	v, err := rolloutAPIFor(h).Rollouts()
	if err != nil || v.Error == "" {
		t.Fatalf("view = %+v err %v", v, err)
	}
}
