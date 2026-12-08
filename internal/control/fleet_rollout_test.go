package control

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

type rolloutFake struct {
	*fleetFake
	calls []string
	view  core.FleetUpdatesView
	err   error
}

type rolloutFakeAPI struct {
	fleetFakeAPI
	r *rolloutFake
}

func (f *rolloutFake) Fleet() core.FleetAPI { return rolloutFakeAPI{fleetFakeAPI{f.fleetFake}, f} }

func (a rolloutFakeAPI) rec(s string) error { a.r.calls = append(a.r.calls, s); return a.r.err }

func (a rolloutFakeAPI) Rollouts() (core.FleetUpdatesView, error) { return a.r.view, a.rec("rollouts") }
func (a rolloutFakeAPI) CheckReleases(_ context.Context, actor string) (core.FleetUpdatesView, error) {
	return a.r.view, a.rec("check|" + actor)
}
func (a rolloutFakeAPI) StartRollout(s core.RolloutSpec, actor string) (core.RolloutView, error) {
	return core.RolloutView{ID: "r1", Version: s.Version, Channel: s.Channel}, a.rec("start|" + s.Version + "|" + s.Channel + "|" + actor)
}
func (a rolloutFakeAPI) PauseRollout(reason, actor string) error {
	return a.rec("pause|" + reason + "|" + actor)
}
func (a rolloutFakeAPI) ResumeRollout(actor string) error { return a.rec("resume|" + actor) }
func (a rolloutFakeAPI) AbortRollout(actor string) error  { return a.rec("abort|" + actor) }
func (a rolloutFakeAPI) RetryRolloutNode(id, actor string) error {
	return a.rec("retry|" + id + "|" + actor)
}
func (a rolloutFakeAPI) SetRolloutSettings(s core.RolloutSettings, actor string) error {
	return a.rec("settings|" + s.Mode + "|" + s.BatchSize + "|" + s.Window.From + "|" + actor)
}
func (a rolloutFakeAPI) PinRelease(v, actor string) error { return a.rec("pin|" + v + "|" + actor) }
func (a rolloutFakeAPI) HoldNode(target, reason, actor string, hold bool) error {
	h := "release"
	if hold {
		h = "hold"
	}
	return a.rec(h + "|" + target + "|" + reason + "|" + actor)
}
func (a rolloutFakeAPI) ImportRelease(dir, actor string) (string, error) {
	return "0.9.0", a.rec("import|" + dir + "|" + actor)
}

func TestFleetRolloutRoundTrip(t *testing.T) {
	f := &rolloutFake{fleetFake: &fleetFake{fakeAPI: &fakeAPI{}}}
	f.view = core.FleetUpdatesView{Pin: "0.5.6", Active: &core.RolloutView{ID: "r1", Phase: "canary"},
		Nodes: []core.RolloutNodeView{{ID: "n1", Name: "web-1", State: "applying"}}}
	c, _ := Dial(startTestServer(t, f, "tok"), "tok")
	defer c.Close()
	ro, ok := c.Fleet().(core.RolloutAPI)
	if !ok {
		t.Fatal("the fleet client does not implement core.RolloutAPI")
	}
	v, err := ro.Rollouts()
	if err != nil || !reflect.DeepEqual(v, f.view) {
		t.Fatalf("rollouts = %+v err %v", v, err)
	}
	if v, err = ro.CheckReleases(context.Background(), "cli"); err != nil || v.Pin != "0.5.6" {
		t.Fatalf("check = %+v err %v", v, err)
	}
	if rv, err := ro.StartRollout(core.RolloutSpec{Version: "0.5.1", Channel: "stable"}, "cli"); err != nil || rv.Version != "0.5.1" {
		t.Fatalf("start = %+v err %v", rv, err)
	}
	for _, err := range []error{
		ro.PauseRollout("why", "cli"), ro.ResumeRollout("cli"), ro.AbortRollout("cli"), ro.RetryRolloutNode("n1", "cli"),
		ro.SetRolloutSettings(core.RolloutSettings{Mode: "auto", BatchSize: "2", Window: core.RolloutWindow{From: "01:00"}}, "cli"),
		ro.PinRelease("0.5.6", "cli"), ro.PinRelease("", "cli"),
		ro.HoldNode("tag:db", "freeze", "cli", true), ro.HoldNode("n1", "", "cli", false),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ver, err := ro.ImportRelease("/b", "cli"); err != nil || ver != "0.9.0" {
		t.Fatalf("import = %q %v", ver, err)
	}
	want := "rollouts check|cli start|0.5.1|stable|cli pause|why|cli resume|cli abort|cli retry|n1|cli " +
		"settings|auto|2|01:00|cli pin|0.5.6|cli pin||cli hold|tag:db|freeze|cli release|n1||cli import|/b|cli"
	if got := strings.Join(f.calls, " "); got != want {
		t.Fatalf("calls:\n got %s\nwant %s", got, want)
	}
}

func TestFleetRolloutErrorsOverTheWire(t *testing.T) {
	f := &rolloutFake{fleetFake: &fleetFake{fakeAPI: &fakeAPI{}}, err: core.ErrNotMaster}
	c, _ := Dial(startTestServer(t, f, "tok"), "tok")
	defer c.Close()
	ro := c.Fleet().(core.RolloutAPI)
	if _, err := ro.Rollouts(); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("err = %v, want ErrNotMaster", err)
	}
	if err := ro.PauseRollout("", "cli"); !errors.Is(err, core.ErrNotMaster) {
		t.Fatalf("err = %v, want ErrNotMaster", err)
	}
}

func TestFleetRolloutUnsupportedFleetAPI(t *testing.T) {
	c, _ := Dial(startTestServer(t, &fleetFake{fakeAPI: &fakeAPI{}}, "tok"), "tok")
	defer c.Close()
	if _, err := c.Fleet().(core.RolloutAPI).Rollouts(); !errors.Is(err, core.ErrRolloutUnsupported) {
		t.Fatalf("err = %v, want ErrRolloutUnsupported", err)
	}
}

func TestFleetRolloutResumeRefusalKeepsItsTextOverTheWire(t *testing.T) {
	msg := "canary alpha failed: retry it (trinetra fleet rollout retry alpha) and resume once it passes, or abort"
	f := &rolloutFake{fleetFake: &fleetFake{fakeAPI: &fakeAPI{}}, err: errors.New(msg)}
	c, _ := Dial(startTestServer(t, f, "tok"), "tok")
	defer c.Close()
	if err := c.Fleet().(core.RolloutAPI).ResumeRollout("cli"); err == nil || err.Error() != msg {
		t.Fatalf("err = %v", err)
	}
}
