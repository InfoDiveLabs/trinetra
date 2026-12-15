package trinetra

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func reporterFixture(t *testing.T, mod func(*config.Config)) (*updateReporter, updatePaths) {
	t.Helper()
	p := testUpdatePaths(t)
	cfg := &config.Config{}
	if mod != nil {
		mod(cfg)
	}
	return &updateReporter{cfg: func() *config.Config { return cfg }, paths: p, running: func() string { return "0.6.0" }}, p
}

func TestUpdateReportReflectsState(t *testing.T) {
	r, p := reporterFixture(t, nil)
	st := update.State{
		Floor:   "0.6.0",
		Pending: &update.Pending{Version: "0.7.0", From: "0.6.0", Phase: "swapped", Origin: "fleet:r1"},
		Last:    &update.Result{Version: "0.6.0", From: "0.5.9", Outcome: "committed", Detail: "ok", At: 1234, Origin: "fleet:r0"},
		Bad:     []string{"0.5.5"},
	}
	if err := update.SaveState(p.dir(), st); err != nil {
		t.Fatal(err)
	}
	got := r.Report()
	if got == nil {
		t.Fatal("nil report")
	}
	if got.Proto != 1 || got.Running != "0.6.0" || got.Floor != "0.6.0" {
		t.Fatalf("%+v", got)
	}
	if got.Pending == nil || got.Pending.Version != "0.7.0" || got.Pending.Phase != "swapped" || got.Pending.Origin != "fleet:r1" {
		t.Fatalf("pending %+v", got.Pending)
	}
	if got.Last == nil || got.Last.Version != "0.6.0" || got.Last.From != "0.5.9" || got.Last.Outcome != "committed" || got.Last.At != 1234 || got.Last.Origin != "fleet:r0" || got.Last.Detail != "ok" {
		t.Fatalf("last %+v", got.Last)
	}
	if !reflect.DeepEqual(got.Bad, []string{"0.5.5"}) {
		t.Fatalf("bad %v", got.Bad)
	}
}

func TestUpdateReportWithoutState(t *testing.T) {
	r, _ := reporterFixture(t, nil)
	got := r.Report()
	if got == nil || got.Pending != nil || got.Last != nil || got.Floor != "" || got.Offer != nil {
		t.Fatalf("%+v", got)
	}
}

func TestUpdateReportArchChannelAccept(t *testing.T) {
	r, _ := reporterFixture(t, nil)
	got := r.Report()
	if got.Arch != runtime.GOARCH || got.Channel != "stable" || !got.Accept {
		t.Fatalf("%+v", got)
	}
	r, _ = reporterFixture(t, func(c *config.Config) { c.Update.Channel = "beta"; c.Update.FleetRollout = "refuse" })
	got = r.Report()
	if got.Channel != "beta" || got.Accept {
		t.Fatalf("%+v", got)
	}
	r, _ = reporterFixture(t, func(c *config.Config) { c.Update.Channel = "off" })
	if got = r.Report(); got.Channel != "off" {
		t.Fatalf("%+v", got)
	}
}

func TestUpdateReportDetectsInstalledBinaries(t *testing.T) {
	r, p := reporterFixture(t, nil)
	for _, n := range []string{"trinetra", "trinetra-web"} {
		os.WriteFile(filepath.Join(p.BinDir, n), []byte("x"), 0o755)
	}
	os.Remove(filepath.Join(p.BinDir, "trinetra-ctl"))
	os.Mkdir(filepath.Join(p.BinDir, "trinetra-ctl"), 0o755)
	if got := r.Report().Binaries; !reflect.DeepEqual(got, []string{"trinetra", "trinetra-web"}) {
		t.Fatalf("binaries %v", got)
	}
}

func TestUpdateReportIncludesOffer(t *testing.T) {
	r, _ := reporterFixture(t, nil)
	if r.Report().Offer != nil {
		t.Fatal("offer without a record")
	}
	want := &fleet.OfferReport{RolloutID: "r1", Version: "0.7.0", State: "accepted", At: 5}
	r.offer = func() *fleet.OfferReport { return want }
	if got := r.Report().Offer; got != want {
		t.Fatalf("offer %+v", got)
	}
}

func TestLiveBuilderUpdateReport(t *testing.T) {
	lb := newLiveBuilder(func() Snapshot { return Snapshot{} }, filepath.Join(t.TempDir(), "missing.json"), func() HostInfo { return HostInfo{} }, nil)
	u, _ := lb.Build()
	if u.Update != nil {
		t.Fatal("a builder without an update source must leave Update nil")
	}
	lb.update = func() *fleet.UpdateReport { return &fleet.UpdateReport{Proto: 1, Running: "0.6.0"} }
	u, _ = lb.Build()
	if u.Update == nil || u.Update.Running != "0.6.0" {
		t.Fatalf("%+v", u.Update)
	}
}
