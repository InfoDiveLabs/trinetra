package trinetra

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// sourceOpener serves a child's release reads from an update.Source, like a master would.
type sourceOpener struct{ s update.Source }

func (o sourceOpener) OpenRelease(ctx context.Context, v, name string) (io.ReadCloser, error) {
	return o.s.ReleaseAsset(ctx, v, name)
}

func (o sourceOpener) OpenChannel(ctx context.Context, name string) (io.ReadCloser, error) {
	return o.s.ChannelAsset(ctx, name)
}

type noRelayOpener struct{}

func (noRelayOpener) OpenRelease(context.Context, string, string) (io.ReadCloser, error) {
	return nil, fleet.ErrNoRelay
}

func (noRelayOpener) OpenChannel(context.Context, string) (io.ReadCloser, error) {
	return nil, fleet.ErrNoRelay
}

func fleetSourceCfg() *config.Config {
	c := config.Default()
	c.Update.Source = "fleet"
	return c
}

func fleetSourceRelease(t *testing.T) mapSource {
	return signedRelease(t, "0.4.1", map[string][]byte{"trinetra-linux-amd64": []byte("x"), "trinetra-web-linux-amd64": []byte("y")})
}

func TestSourceFleetDueCheckVerifiesRelayedPointer(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	pb, sig := signedPointer(t, now.Add(-time.Hour), now.Add(13*24*time.Hour))
	relay := channelSource{channel: map[string][]byte{"stable.json": pb, "stable.json.sig": sig}, release: fleetSourceRelease(t)}
	u := updater{paths: p, keys: testKeys(), fleetSrc: fleetReleaseSource{c: sourceOpener{relay}}, now: func() time.Time { return now },
		arch: "amd64", running: mustVer("0.4.1")}
	var got []Alert
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(a Alert) { got = append(got, a) })
	st, err := update.LoadState(p.dir())
	if err != nil {
		t.Fatal(err)
	}
	if st.LastCheck == 0 || st.LastPointerIssued == "" || st.LastCheckError != "" {
		t.Fatalf("the relayed pointer was not verified and recorded: %+v", st)
	}
	if staleAlerts(got) != 0 {
		t.Fatalf("alerts = %+v", got)
	}
}

func TestSourceFleetDueCheckRejectsTamperedRelayedPointer(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	pb, sig := signedPointer(t, now.Add(-time.Hour), now.Add(13*24*time.Hour))
	pb = []byte(strings.Replace(string(pb), "0.4.1", "9.9.9", 1))
	relay := channelSource{channel: map[string][]byte{"stable.json": pb, "stable.json.sig": sig}, release: fleetSourceRelease(t)}
	u := updater{paths: p, keys: testKeys(), fleetSrc: fleetReleaseSource{c: sourceOpener{relay}}, now: func() time.Time { return now },
		arch: "amd64", running: mustVer("0.4.0")}
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(Alert) {})
	st, _ := update.LoadState(p.dir())
	if st.Available != "" || st.LastCheckError == "" {
		t.Fatalf("a tampered relayed pointer was accepted: %+v", st)
	}
}

func TestSourceFleetExpiredRelayedPointerRaisesFreezeAlert(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	update.SaveState(p.dir(), update.State{LastPointerIssued: now.Add(-2 * 24 * time.Hour).Format(time.RFC3339)})
	pb, sig := signedPointer(t, now.Add(-15*24*time.Hour), now.Add(-24*time.Hour))
	relay := channelSource{channel: map[string][]byte{"stable.json": pb, "stable.json.sig": sig}, release: fleetSourceRelease(t)}
	u := updater{paths: p, keys: testKeys(), fleetSrc: fleetReleaseSource{c: sourceOpener{relay}}, now: func() time.Time { return now },
		arch: "amd64", running: mustVer("0.4.1")}
	var got []Alert
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(a Alert) { got = append(got, a) })
	if staleAlerts(got) != 1 {
		t.Fatalf("alerts = %+v", got)
	}
}

func TestSourceFleetMissingRelayedPointerRaisesFreezeAlert(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	update.SaveState(p.dir(), update.State{LastPointerIssued: now.Add(-2 * 24 * time.Hour).Format(time.RFC3339)})
	relay := channelSource{channel: map[string][]byte{}, release: fleetSourceRelease(t)}
	u := updater{paths: p, keys: testKeys(), fleetSrc: fleetReleaseSource{c: sourceOpener{relay}}, now: func() time.Time { return now },
		arch: "amd64", running: mustVer("0.4.1")}
	var got []Alert
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(a Alert) { got = append(got, a) })
	if staleAlerts(got) != 1 {
		t.Fatalf("a master that has no pointer for the channel must read as withheld: %+v", got)
	}
}

func TestSourceFleetOldMasterIsNotAFreeze(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	update.SaveState(p.dir(), update.State{LastPointerIssued: now.Add(-2 * 24 * time.Hour).Format(time.RFC3339)})
	u := updater{paths: p, keys: testKeys(), fleetSrc: fleetReleaseSource{c: noRelayOpener{}}, now: func() time.Time { return now },
		arch: "amd64", running: mustVer("0.4.1")}
	var got []Alert
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(a Alert) { got = append(got, a) })
	st, _ := update.LoadState(p.dir())
	if st.LastCheckError != "master does not relay channel pointers" {
		t.Fatalf("LastCheckError = %q", st.LastCheckError)
	}
	if staleAlerts(got) != 0 || st.StaleNotified {
		t.Fatalf("an old master raised a freeze alert: %+v %+v", got, st)
	}
}

func TestSourceFleetNeedsChildRole(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	p := testUpdatePaths(t)
	u := updater{paths: p, keys: testKeys(), now: func() time.Time { return now }, arch: "amd64", running: mustVer("0.4.1")}
	if _, err := u.check(context.Background(), fleetSourceCfg()); err == nil || !strings.Contains(err.Error(), "update.source=fleet needs fleet.role=child") {
		t.Fatalf("check err = %v", err)
	}
	var got []Alert
	runDueCheck(context.Background(), u, fleetSourceCfg(), func(a Alert) { got = append(got, a) })
	st, _ := update.LoadState(p.dir())
	if !strings.Contains(st.LastCheckError, "fleet.role=child") || staleAlerts(got) != 0 {
		t.Fatalf("state = %+v alerts = %+v", st, got)
	}
}

func TestSourceFleetUpdateSourceHelper(t *testing.T) {
	if updateSource(fleetSourceCfg()) != nil {
		t.Fatal("updateSource(fleet) must not build a network source")
	}
}

func TestSourceFleetChildRegistryFeedsNewUpdater(t *testing.T) {
	setChildReleaseSource(nil)
	if newUpdater(fleetSourceCfg()).fleetSrc != nil {
		t.Fatal("a host without a fleet link got a fleet source")
	}
	setChildReleaseSource(fleetReleaseSource{c: noRelayOpener{}})
	t.Cleanup(func() { setChildReleaseSource(nil) })
	if newUpdater(fleetSourceCfg()).fleetSrc == nil {
		t.Fatal("the child's fleet source did not reach the updater")
	}
}
