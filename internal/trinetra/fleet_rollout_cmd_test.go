package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

type fakeRolloutCLI struct {
	calls    []string
	view     core.FleetUpdatesView
	settings core.RolloutSettings
	err      error
	setErr   error
}

func (f *fakeRolloutCLI) rec(s string) error { f.calls = append(f.calls, s); return f.err }

func (f *fakeRolloutCLI) Rollouts() (core.FleetUpdatesView, error) { return f.view, f.rec("rollouts") }
func (f *fakeRolloutCLI) CheckReleases(_ context.Context, actor string) (core.FleetUpdatesView, error) {
	return f.view, f.rec("check|" + actor)
}
func (f *fakeRolloutCLI) StartRollout(s core.RolloutSpec, actor string) (core.RolloutView, error) {
	return core.RolloutView{ID: "r1", Version: "0.5.1", Channel: "stable"}, f.rec("start|" + s.Version + "|" + s.Channel + "|" + actor)
}
func (f *fakeRolloutCLI) PauseRollout(reason, actor string) error {
	return f.rec("pause|" + reason + "|" + actor)
}
func (f *fakeRolloutCLI) ResumeRollout(actor string) error { return f.rec("resume|" + actor) }
func (f *fakeRolloutCLI) AbortRollout(actor string) error  { return f.rec("abort|" + actor) }
func (f *fakeRolloutCLI) RetryRolloutNode(id, actor string) error {
	return f.rec("retry|" + id + "|" + actor)
}
func (f *fakeRolloutCLI) SetRolloutSettings(s core.RolloutSettings, actor string) error {
	f.settings = s
	f.rec("settings|" + actor)
	return f.setErr
}
func (f *fakeRolloutCLI) PinRelease(v, actor string) error { return f.rec("pin|" + v + "|" + actor) }
func (f *fakeRolloutCLI) HoldNode(t, reason, actor string, hold bool) error {
	return f.rec("hold|" + t + "|" + reason + "|" + actor + "|" + map[bool]string{true: "on", false: "off"}[hold])
}
func (f *fakeRolloutCLI) ImportRelease(dir, actor string) (string, error) {
	return "0.9.0", f.rec("import|" + dir + "|" + actor)
}

func runRolloutCLI(t *testing.T, f *fakeRolloutCLI, args ...string) (code int, out, errs string) {
	t.Helper()
	_, o, e := fleetCLIEnv(t)
	t.Setenv("SUDO_USER", "ops")
	code = fleetRolloutRun(func() (core.RolloutAPI, func(), error) { return f, func() {}, nil }, args)
	return code, o.String(), e.String()
}

func TestRolloutCLIClosesTheDaemonConnectionAfterTheCall(t *testing.T) {
	_, _, _ = fleetCLIEnv(t)
	f := &fakeRolloutCLI{}
	closed := false
	var usedAfterClose bool
	api := &closedCheckAPI{fakeRolloutCLI: f, closed: &closed, bad: &usedAfterClose}
	code := fleetRolloutRun(func() (core.RolloutAPI, func(), error) { return api, func() { closed = true }, nil }, []string{"pause"})
	if code != 0 || !closed || usedAfterClose {
		t.Fatalf("code=%d closed=%v usedAfterClose=%v", code, closed, usedAfterClose)
	}
}

type closedCheckAPI struct {
	*fakeRolloutCLI
	closed, bad *bool
}

func (a *closedCheckAPI) PauseRollout(reason, actor string) error {
	if *a.closed {
		*a.bad = true
		return errors.New("use of closed network connection")
	}
	return a.fakeRolloutCLI.PauseRollout(reason, actor)
}

func sampleUpdatesView() core.FleetUpdatesView {
	return core.FleetUpdatesView{
		Settings:   core.RolloutSettings{Mode: "auto", BatchSize: "25%", SoakSec: 600, CanarySoakSec: 1800, NodeTimeoutSec: 1200, CanaryTag: "canary", CanaryCount: 1, IncludeMaster: true},
		Pin:        "0.5.6",
		WindowOpen: true,
		Channels:   []core.RolloutChannelView{{Channel: "stable", Version: "0.5.1", CheckedAt: time.Now().Add(-time.Minute).Unix(), Cached: true}},
		Available:  "0.5.1", AvailableCh: "stable",
		Holds:  []core.RolloutHoldView{{Target: "tag:db", Reason: "freeze", By: "cli:ops"}},
		Active: &core.RolloutView{ID: "r1", Version: "0.5.1", Channel: "stable", Phase: "canary", Paused: true, PauseReason: "failure", Healthy: 1, Total: 3},
		Nodes: []core.RolloutNodeView{
			{ID: "master", Name: "m", Self: true, Running: "0.5.1", State: "healthy", Group: "master", Arch: "amd64", Channel: "stable", Accept: true, Reported: true},
			{ID: "n1", Name: "web-1", Running: "0.5.0", State: "failed", Reason: "rolled back", Group: "canary", Link: "online", Arch: "amd64", Channel: "stable", Accept: true, Reported: true},
			{ID: "n2", Name: "old-1", Skip: "unsupported", Link: "online"},
		},
		History: []core.RolloutHistoryView{{ID: "h1", Version: "0.5.0", Outcome: "superseded", Healthy: 3}},
	}
}

func TestFleetRolloutCmdSubcommands(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"check"}, "check|cli:ops"},
		{[]string{"start"}, "start|||cli:ops"},
		{[]string{"start", "--version", "0.5.1", "--channel", "beta"}, "start|0.5.1|beta|cli:ops"},
		{[]string{"pause", "--reason", "maint"}, "pause|maint|cli:ops"},
		{[]string{"pause"}, "pause||cli:ops"},
		{[]string{"resume"}, "resume|cli:ops"},
		{[]string{"abort"}, "abort|cli:ops"},
		{[]string{"retry", "web-1"}, "retry|web-1|cli:ops"},
		{[]string{"pin", "0.5.6"}, "pin|0.5.6|cli:ops"},
		{[]string{"unpin"}, "pin||cli:ops"},
		{[]string{"hold", "tag:db", "--reason", "freeze"}, "hold|tag:db|freeze|cli:ops|on"},
		{[]string{"release", "web-1"}, "hold|web-1||cli:ops|off"},
		{[]string{"import", "/srv/bundle"}, "import|/srv/bundle|cli:ops"},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			f := &fakeRolloutCLI{view: sampleUpdatesView()}
			code, out, errs := runRolloutCLI(t, f, c.args...)
			if code != 0 {
				t.Fatalf("exit %d stderr=%s", code, errs)
			}
			if got := f.calls[len(f.calls)-1]; got != c.want {
				t.Fatalf("call = %q, want %q (out=%s)", got, c.want, out)
			}
		})
	}
}

func TestFleetRolloutCmdUsageErrors(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}, {"retry"}, {"pin"}, {"hold"}, {"release"}, {"import"}, {"resume", "extra"}, {"settings"}, {"settings", "set"}, {"settings", "set", "nokey"}} {
		f := &fakeRolloutCLI{}
		code, _, errs := runRolloutCLI(t, f, args...)
		if code != 2 || errs == "" {
			t.Errorf("%v: exit=%d stderr=%q", args, code, errs)
		}
		if len(f.calls) != 0 {
			t.Errorf("%v: API was called: %v", args, f.calls)
		}
	}
}

func TestFleetRolloutCmdStatusText(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView()}
	code, out, errs := runRolloutCLI(t, f, "status")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	for _, want := range []string{"auto", "0.5.6", "0.5.1", "canary", "paused", "failure", "web-1", "rolled back", "old-1", "unsupported", "tag:db", "freeze", "superseded"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
}

func TestFleetRolloutCmdStatusDoesNotRepeatTheSkipReason(t *testing.T) {
	v := sampleUpdatesView()
	v.Nodes[2].Reason = "unsupported"
	_, out, _ := runRolloutCLI(t, &fakeRolloutCLI{view: v}, "status")
	if strings.Contains(out, "unsupported unsupported") {
		t.Fatalf("skip reason repeated:\n%s", out)
	}
}

func TestFleetRolloutCmdStatusJSON(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView()}
	code, out, errs := runRolloutCLI(t, f, "status", "--json")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	var v core.FleetUpdatesView
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Pin != "0.5.6" || len(v.Nodes) != 3 {
		t.Fatalf("json = %v %+v", err, v)
	}
}

func TestFleetRolloutCmdStatusIdle(t *testing.T) {
	f := &fakeRolloutCLI{view: core.FleetUpdatesView{Settings: core.RolloutSettings{Mode: "manual"}, WindowOpen: true}}
	code, out, _ := runRolloutCLI(t, f, "status")
	if code != 0 || !strings.Contains(out, "No active rollout") {
		t.Fatalf("exit %d out=%s", code, out)
	}
}

func TestFleetRolloutCmdSettingsSet(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView()}
	code, _, errs := runRolloutCLI(t, f, "settings", "set", "mode=manual", "batch_size=2", "soak=15m", "canary_soak=1h", "node_timeout=30m",
		"max_failures=1", "include_master=false", "canary_tag=first", "canary_count=2", "window=mon,tue 01:00-05:00 Asia/Kolkata")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	s := f.settings
	if s.Mode != "manual" || s.BatchSize != "2" || s.SoakSec != 900 || s.CanarySoakSec != 3600 || s.NodeTimeoutSec != 1800 || s.MaxFailures != 1 ||
		s.IncludeMaster || s.CanaryTag != "first" || s.CanaryCount != 2 {
		t.Fatalf("settings = %+v", s)
	}
	if s.Window.From != "01:00" || s.Window.To != "05:00" || s.Window.TZ != "Asia/Kolkata" || len(s.Window.Weekdays) != 2 || s.Window.Weekdays[0] != 1 {
		t.Fatalf("window = %+v", s.Window)
	}
	if f.calls[len(f.calls)-1] != "settings|cli:ops" {
		t.Fatalf("calls = %v", f.calls)
	}
	runRolloutCLI(t, f, "settings", "set", "window=off")
	if w := f.settings.Window; w.From != "" || w.To != "" || w.TZ != "" || len(w.Weekdays) != 0 {
		t.Fatalf("window not cleared: %+v", f.settings.Window)
	}
}

func TestFleetRolloutCmdSettingsErrors(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView()}
	for _, kv := range []string{"unknown=1", "soak=banana", "max_failures=x", "include_master=maybe", "window=nonsense"} {
		code, _, errs := runRolloutCLI(t, f, "settings", "set", kv)
		if code != 2 || errs == "" {
			t.Errorf("%s: exit=%d stderr=%q", kv, code, errs)
		}
	}
	f.setErr = errors.New("batch_size \"0\" must be a count >= 1")
	code, _, errs := runRolloutCLI(t, f, "settings", "set", "batch_size=0")
	if code != 1 || !strings.Contains(errs, "must be a count") {
		t.Fatalf("server validation error not surfaced: exit=%d %q", code, errs)
	}
}

func TestFleetRolloutCmdSettingsShow(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView()}
	code, out, _ := runRolloutCLI(t, f, "settings", "show")
	if code != 0 || !strings.Contains(out, "batch_size") || !strings.Contains(out, "25%") {
		t.Fatalf("exit %d out=%s", code, out)
	}
	code, out, _ = runRolloutCLI(t, f, "settings", "show", "--json")
	var s core.RolloutSettings
	if code != 0 || json.Unmarshal([]byte(out), &s) != nil || s.BatchSize != "25%" {
		t.Fatalf("exit %d out=%s", code, out)
	}
}

func TestFleetRolloutCmdNotMaster(t *testing.T) {
	f := &fakeRolloutCLI{err: core.ErrNotMaster}
	code, _, errs := runRolloutCLI(t, f, "status")
	if code != 1 || !strings.Contains(errs, "not a fleet master") {
		t.Fatalf("exit %d %q", code, errs)
	}
	f = &fakeRolloutCLI{err: core.ErrRolloutUnsupported}
	if code, _, errs = runRolloutCLI(t, f, "check"); code != 1 || !strings.Contains(errs, "does not support") {
		t.Fatalf("exit %d %q", code, errs)
	}
}

func TestFleetRolloutCmdDispatchedFromFleet(t *testing.T) {
	_, _, errs := fleetCLIEnv(t)
	if code := cmdFleet([]string{"rollout"}); code != 2 || !strings.Contains(errs.String(), "rollout") {
		t.Fatalf("exit %d %s", code, errs.String())
	}
	if !strings.Contains(fleetUsage, "fleet rollout status") {
		t.Fatal("usage does not mention fleet rollout")
	}
}

func TestFleetRolloutCmdResumeRefusalExitsNonZeroWithTheReason(t *testing.T) {
	f := &fakeRolloutCLI{view: sampleUpdatesView(), err: errors.New(blockedMsg)}
	code, out, errs := runRolloutCLI(t, f, "resume")
	if code == 0 || !strings.Contains(errs, blockedMsg) || strings.Contains(out, "resumed") {
		t.Fatalf("exit %d out=%q err=%q", code, out, errs)
	}
}

func TestFleetRolloutCmdStatusShowsWhyResumeIsBlocked(t *testing.T) {
	v := sampleUpdatesView()
	v.Active.ResumeBlocked = blockedMsg
	code, out, errs := runRolloutCLI(t, &fakeRolloutCLI{view: v}, "status")
	if code != 0 || !strings.Contains(out, "Resume blocked: "+blockedMsg) {
		t.Fatalf("exit %d out=%s err=%s", code, out, errs)
	}
	v.Active.ResumeBlocked = ""
	if _, out, _ := runRolloutCLI(t, &fakeRolloutCLI{view: v}, "status"); strings.Contains(out, "Resume blocked") {
		t.Fatalf("no reason, no line:\n%s", out)
	}
}
