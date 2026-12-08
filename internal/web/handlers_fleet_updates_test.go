package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
)

func updatesView() core.FleetUpdatesView {
	return core.FleetUpdatesView{
		Settings: core.RolloutSettings{Mode: "auto", BatchSize: "25%", SoakSec: 600, CanarySoakSec: 1800, NodeTimeoutSec: 1200,
			CanaryTag: "canary", CanaryCount: 1, MaxFailures: 0, IncludeMaster: true,
			Window: core.RolloutWindow{Weekdays: []int{1, 2}, From: "01:00", To: "05:00", TZ: "UTC"}},
		Pin:        "0.5.6",
		WindowOpen: true,
		Channels: []core.RolloutChannelView{
			{Channel: "stable", Version: "0.5.1", CheckedAt: 1_800_000_000, Cached: true},
			{Channel: "beta", Error: "no pointer"},
		},
		Available: "0.5.1", AvailableCh: "stable",
		Holds:   []core.RolloutHoldView{{Target: "tag:db", Reason: "freeze <b>window</b>", By: "root"}},
		Active:  &core.RolloutView{ID: "r1", Version: "0.5.1", Channel: "stable", Phase: "canary", Paused: true, PauseReason: "failure", Healthy: 1, Total: 3, Failures: 1, Cached: true},
		History: []core.RolloutHistoryView{{ID: "h1", Version: "0.5.0", Channel: "stable", Outcome: "aborted", Healthy: 2, Failed: 1}},
		Nodes: []core.RolloutNodeView{
			{ID: "master", Name: "master-host", Self: true, Running: "0.5.1", State: "healthy", Group: "master", Reported: true, Accept: true},
			{ID: "n1", Name: "web-1", Running: "0.5.0", State: "failed", Reason: "rolled back", Group: "canary", Reported: true, Accept: true, Link: "online"},
			{ID: "n2", Name: "<img src=x onerror=alert(1)>", Running: "0.5.0", State: "applying", Group: "batch 1", Reported: true, Accept: true, Link: "online"},
		},
	}
}

func rolloutDeps(t *testing.T, view core.FleetUpdatesView) (Deps, *fakeRollouts) {
	t.Helper()
	ro := &fakeRollouts{view: view}
	return fleetAdminDeps(t, &fakeFleet{rollout: ro}), ro
}

var fleetUpdatesPosts = []struct {
	path string
	form url.Values
	call string
}{
	{"/fleet/updates/check", url.Values{}, "check|root"},
	{"/fleet/updates/start", url.Values{"version": {"0.5.1"}, "channel": {"stable"}}, "start|0.5.1|stable|root"},
	{"/fleet/updates/pause", url.Values{"reason": {"maintenance"}}, "pause|maintenance|root"},
	{"/fleet/updates/resume", url.Values{}, "resume|root"},
	{"/fleet/updates/abort", url.Values{}, "abort|root"},
	{"/fleet/updates/retry", url.Values{"node": {"n1"}}, "retry|n1|root"},
	{"/fleet/updates/pin", url.Values{"version": {"0.5.6"}}, "pin|0.5.6|root"},
	{"/fleet/updates/pin", url.Values{"version": {""}}, "pin||root"},
	{"/fleet/updates/hold", url.Values{"target": {"tag:db"}, "reason": {"freeze"}}, "hold|tag:db|freeze|root"},
	{"/fleet/updates/release", url.Values{"target": {"n1"}}, "release|n1||root"},
}

func TestFleetUpdatesNon404OnSoloAndChild(t *testing.T) {
	for name, d := range map[string]Deps{"solo": fleetSoloDeps(t), "child": fleetChildDeps(t)} {
		for _, p := range []string{"/fleet/updates", "/fleet/updates/table"} {
			if rr := fleetGetAsViewer(t, d, p); rr.Code != http.StatusNotFound {
				t.Errorf("%s GET %s = %d, want 404", name, p, rr.Code)
			}
		}
	}
}

func TestFleetUpdatesViewerReadOnly(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	rr := fleetGetAsViewer(t, d, "/fleet/updates")
	if rr.Code != http.StatusOK {
		t.Fatalf("viewer GET = %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{"web-1", "rolled back", "0.5.6", "0.5.1", "canary", "paused", "aborted"} {
		if !strings.Contains(body, want) {
			t.Errorf("viewer page lacks %q", want)
		}
	}
	if strings.Contains(body, "<form method=\"post\"") || strings.Contains(body, `action="/fleet/updates/`) {
		t.Error("viewer sees a mutation form")
	}
	h := newHandler(d)
	users, sessions := newUserStore(d.StateDir), newSessionStore(d.StateDir)
	for _, p := range fleetUpdatesPosts {
		req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodPost, p.path)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("viewer POST %s = %d, want 403", p.path, w.Code)
		}
	}
	if len(ro.calls) != 0 {
		t.Errorf("viewer reached the API: %v", ro.calls)
	}
}

func TestFleetUpdatesPostsRequireCSRF(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	h := newHandler(d)
	_, cookie, _ := seedAdmin(t, "root", newUserStore(d.StateDir), newSessionStore(d.StateDir))
	for _, p := range fleetUpdatesPosts {
		if rr := postForm(h, p.path, p.form, cookie, ""); rr.Code != http.StatusForbidden {
			t.Errorf("POST %s without CSRF = %d, want 403", p.path, rr.Code)
		}
	}
	if len(ro.calls) != 0 {
		t.Errorf("API called without CSRF: %v", ro.calls)
	}
}

func TestFleetUpdatesAdminPostsCallAPIWithActorAndAudit(t *testing.T) {
	for _, p := range fleetUpdatesPosts {
		t.Run(p.path+"?"+p.form.Encode(), func(t *testing.T) {
			d, ro := rolloutDeps(t, updatesView())
			rr := fleetAdminPost(t, d, p.path, p.form)
			if rr.Code != http.StatusSeeOther {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			if len(ro.calls) != 1 || ro.calls[0] != p.call {
				t.Fatalf("calls = %v, want %q", ro.calls, p.call)
			}
			loc := rr.Header().Get("Location")
			if !strings.HasPrefix(loc, "/fleet/updates?flash=") {
				t.Fatalf("redirect = %q", loc)
			}
			recs := readAuditRecords(t, d.StateDir)
			if len(recs) == 0 || !strings.HasPrefix(recs[len(recs)-1].Action, "fleet.rollout.") || recs[len(recs)-1].User != "root" {
				t.Fatalf("audit = %+v", recs)
			}
		})
	}
}

func TestFleetUpdatesAPIErrorRendersInlineWithoutRedirect(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	ro.err = rolloutTestErr("no active rollout <b>x</b>")
	rr := fleetAdminPost(t, d, "/fleet/updates/pause", url.Values{"reason": {"x"}})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "no active rollout &lt;b&gt;x&lt;/b&gt;") {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
}

type rolloutTestErr string

func (e rolloutTestErr) Error() string { return string(e) }

func TestFleetUpdatesFlashIsFixedCodesOnly(t *testing.T) {
	d, _ := rolloutDeps(t, updatesView())
	rr := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates?flash=%3Cscript%3Ealert(1)%3C/script%3E")
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "<script>alert(1)") || strings.Contains(rr.Body.String(), "alert(1)</script>") {
		t.Fatalf("status %d; arbitrary flash text leaked", rr.Code)
	}
	rr = fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates?flash=paused")
	if !strings.Contains(rr.Body.String(), `class="flash"`) {
		t.Errorf("known flash code not rendered")
	}
}

func TestFleetUpdatesEscapesUntrustedText(t *testing.T) {
	d, _ := rolloutDeps(t, updatesView())
	body := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	for _, bad := range []string{"<img src=x", "<b>window</b>"} {
		if strings.Contains(body, bad) {
			t.Errorf("unescaped %q in page", bad)
		}
	}
	if !strings.Contains(body, "&lt;img src=x") {
		t.Error("node name not rendered escaped")
	}
}

func TestFleetUpdatesTableFragmentRendersEveryStateAndSkipReason(t *testing.T) {
	states := []string{"pending", "offered", "applying", "soaking", "healthy", "failed", "skipped", "deferred"}
	skips := []string{"unsupported", "refuses", "channel", "held", "blocked", "current", "bad", "revoked", "excluded"}
	v := updatesView()
	v.Nodes = nil
	for _, s := range states {
		v.Nodes = append(v.Nodes, core.RolloutNodeView{ID: "s-" + s, Name: "node-" + s, State: s, Reported: true})
	}
	for _, s := range skips {
		v.Nodes = append(v.Nodes, core.RolloutNodeView{ID: "k-" + s, Name: "skip-" + s, State: "skipped", Skip: s})
	}
	d, _ := rolloutDeps(t, v)
	rr := fleetGetAsViewer(t, d, "/fleet/updates/table")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(strings.ToLower(body), "<html") || !strings.Contains(body, "<tbody") || !strings.Contains(body, "hx-get=\"/fleet/updates/table\"") {
		t.Fatalf("not a self-polling tbody fragment:\n%s", body)
	}
	for _, s := range states {
		if !strings.Contains(body, "node-"+s) || !strings.Contains(body, ">"+s+"<") {
			t.Errorf("state %q not rendered", s)
		}
	}
	for _, s := range skips {
		if !strings.Contains(body, "skip-"+s) || !strings.Contains(body, skipReasonText(s)) {
			t.Errorf("skip reason %q not rendered", s)
		}
	}
}

func TestFleetUpdatesAdminSeesControlsPerState(t *testing.T) {
	d, _ := rolloutDeps(t, updatesView())
	body := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	for _, want := range []string{`action="/fleet/updates/resume"`, `action="/fleet/updates/abort"`, `action="/fleet/updates/retry"`, `action="/fleet/updates/pin"`,
		`action="/fleet/updates/hold"`, `action="/fleet/updates/release"`, `action="/fleet/updates/settings"`, `action="/fleet/updates/check"`} {
		if !strings.Contains(body, want) {
			t.Errorf("admin page lacks %s", want)
		}
	}
	if strings.Contains(body, `action="/fleet/updates/pause"`) {
		t.Error("pause offered on an already paused rollout")
	}
	if !strings.Contains(body, `name="csrf_token"`) {
		t.Error("forms lack a csrf_token")
	}
}

func TestFleetUpdatesStartOnlyWithoutActiveRollout(t *testing.T) {
	v := updatesView()
	v.Active = nil
	d, _ := rolloutDeps(t, v)
	body := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	if !strings.Contains(body, `action="/fleet/updates/start"`) {
		t.Error("no start form without an active rollout")
	}
	d, _ = rolloutDeps(t, updatesView())
	if strings.Contains(fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String(), `action="/fleet/updates/start"`) {
		t.Error("start offered while a rollout is active")
	}
}

func TestFleetUpdatesSettingsRoundTrip(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	body := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	form := formValuesForButton(t, body, "do", "save-settings")
	if form.Get("mode") != "auto" || form.Get("batch_size") != "25%" || form.Get("soak") != "10m" || form.Get("canary_soak") != "30m" || form.Get("node_timeout") != "20m" ||
		form.Get("window_from") != "01:00" || form.Get("window_to") != "05:00" || form.Get("window_tz") != "UTC" || form.Get("include_master") != "1" {
		t.Fatalf("settings form not prefilled from the view: %v", form)
	}
	if got := form["window_day"]; len(got) != 2 {
		t.Fatalf("window days = %v", got)
	}
	form.Set("mode", "manual")
	form.Set("soak", "15m")
	form.Set("max_failures", "2")
	form.Del("include_master")
	rr := fleetAdminPost(t, d, "/fleet/updates/settings", form)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	s := ro.settings
	if s.Mode != "manual" || s.SoakSec != 900 || s.MaxFailures != 2 || s.IncludeMaster || s.CanarySoakSec != 1800 || s.Window.From != "01:00" || len(s.Window.Weekdays) != 2 {
		t.Fatalf("settings = %+v", s)
	}
}

func TestFleetUpdatesSettingsInvalidInputNeverReachesAPI(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	base := func() url.Values {
		return url.Values{"mode": {"auto"}, "batch_size": {"25%"}, "soak": {"10m"}, "canary_soak": {"30m"}, "node_timeout": {"20m"},
			"max_failures": {"0"}, "canary_tag": {"canary"}, "canary_count": {"1"}}
	}
	for field, bad := range map[string]string{"soak": "banana", "max_failures": "x", "canary_count": "y", "window_day": "9"} {
		f := base()
		f.Set(field, bad)
		rr := fleetAdminPost(t, d, "/fleet/updates/settings", f)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s=%s: status %d", field, bad, rr.Code)
		}
	}
	if len(ro.calls) != 0 {
		t.Fatalf("API called: %v", ro.calls)
	}
	ro.err = rolloutTestErr(`batch_size "0" must be a count >= 1 or a percentage`)
	f := base()
	f.Set("batch_size", "0")
	rr := fleetAdminPost(t, d, "/fleet/updates/settings", f)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "must be a count") {
		t.Fatalf("API validation error not shown inline: %d", rr.Code)
	}
}

func TestFleetUpdatesUnsupportedDaemon(t *testing.T) {
	fleet := &fakeFleet{status: core.FleetStatus{Role: config.RoleMaster}}
	d := fleetAdminDeps(t, fleet)
	rr := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "does not support") {
		t.Fatalf("status %d: unsupported notice missing", rr.Code)
	}
	if strings.Contains(rr.Body.String(), `action="/fleet/updates/`) {
		t.Error("controls rendered on an unsupported daemon")
	}
	// A FleetAPI that is not a RolloutAPI at all.
	d.Fleet = func() core.FleetAPI { return struct{ core.FleetAPI }{fleet} }
	rr = fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "does not support") {
		t.Fatalf("plain FleetAPI: status %d", rr.Code)
	}
	if rr = fleetAdminPost(t, d, "/fleet/updates/check", url.Values{}); rr.Code != http.StatusNotImplemented {
		t.Fatalf("POST on unsupported = %d, want 501", rr.Code)
	}
}

func TestFleetUpdatesInertEngineNotice(t *testing.T) {
	v := updatesView()
	v.Error = "fleet: rollout.json is unreadable: boom"
	d, _ := rolloutDeps(t, v)
	body := fleetGetAsViewer(t, d, "/fleet/updates").Body.String()
	if !strings.Contains(body, "rollout.json is unreadable") {
		t.Error("inert engine error not shown")
	}
}

func TestFleetUpdatesNavEntry(t *testing.T) {
	d, _ := rolloutDeps(t, updatesView())
	body := fleetGetAsViewer(t, d, "/fleet").Body.String()
	if !strings.Contains(body, `href="/fleet/updates"`) {
		t.Error("fleet nav has no Updates entry for a viewer")
	}
	if strings.Contains(fleetGetAsViewer(t, fleetSoloDeps(t), "/").Body.String(), `href="/fleet/updates"`) {
		t.Error("solo nav shows fleet updates")
	}
}

func TestUpdatesPageFleetBanners(t *testing.T) {
	d, _ := rolloutDeps(t, updatesView())
	d.API = fakeAPI{updateStatus: core.UpdateStatusView{Running: "0.5.0"}, fleet: d.API.(fakeAPI).fleet}
	body := fleetGetAsRole(t, d, RoleAdmin, "/updates").Body.String()
	if !strings.Contains(body, `href="/fleet/updates"`) || !strings.Contains(body, "fleet master") {
		t.Errorf("master banner missing:\n%s", body)
	}
	cd := fleetChildDeps(t)
	cd.API = fakeAPI{updateStatus: core.UpdateStatusView{Running: "0.5.0"}, fleet: cd.API.(fakeAPI).fleet}
	body = fleetGetAsRole(t, cd, RoleAdmin, "/updates").Body.String()
	if !strings.Contains(body, "fleet master") || strings.Contains(body, `href="/fleet/updates"`) {
		t.Errorf("child banner wrong:\n%s", body)
	}
	solo := fleetSoloDeps(t)
	solo.API = fakeAPI{updateStatus: core.UpdateStatusView{Running: "0.5.0"}, fleet: solo.API.(fakeAPI).fleet}
	if strings.Contains(fleetGetAsRole(t, solo, RoleAdmin, "/updates").Body.String(), "id=\"fleet-update-banner\"") {
		t.Error("solo host shows a fleet banner")
	}
}

func TestFleetUpdateRowNoteDoesNotRepeatTheSkipReason(t *testing.T) {
	v := core.FleetUpdatesView{Nodes: []core.RolloutNodeView{
		{ID: "a", Name: "a", State: "skipped", Skip: "unsupported", Reason: "unsupported"},
		{ID: "b", Name: "b", State: "skipped", Skip: "blocked", Reason: "needs 0.3.0 first"},
	}}
	rows := newFleetUpdateRows(v)
	if rows[0].Note != skipReasonText("unsupported") {
		t.Errorf("note = %q", rows[0].Note)
	}
	if want := skipReasonText("blocked") + "; needs 0.3.0 first"; rows[1].Note != want {
		t.Errorf("note = %q, want %q", rows[1].Note, want)
	}
}

func TestFleetUpdatesPageExplainsTheCatchupPhase(t *testing.T) {
	v := updatesView()
	v.Active.Phase, v.Active.Paused = "catchup", false
	d, _ := rolloutDeps(t, v)
	body := fleetGetAsViewer(t, d, "/fleet/updates").Body.String()
	if !strings.Contains(body, "rollout complete") {
		t.Errorf("a catchup rollout is not shown as complete:\n%s", body)
	}
	v.Active.Phase = "canary"
	d, _ = rolloutDeps(t, v)
	if body := fleetGetAsViewer(t, d, "/fleet/updates").Body.String(); strings.Contains(body, "rollout complete") {
		t.Error("a canary rollout is shown as complete")
	}
}

const resumeBlockedText = "canary web-1 failed: retry it (trinetra fleet rollout retry web-1) and resume once it passes, or abort"

func TestFleetUpdatesResumeBlockedHidesResumeAndShowsTheReason(t *testing.T) {
	v := updatesView()
	v.Active.ResumeBlocked = resumeBlockedText
	d, _ := rolloutDeps(t, v)
	body := fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	if strings.Contains(body, `action="/fleet/updates/resume"`) {
		t.Error("Resume offered while it is blocked")
	}
	if !strings.Contains(body, "Resume blocked") || !strings.Contains(body, "canary web-1 failed") {
		t.Errorf("reason not shown:\n%s", body)
	}
	for _, want := range []string{`action="/fleet/updates/retry"`, `action="/fleet/updates/abort"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	d, _ = rolloutDeps(t, updatesView())
	body = fleetGetAsRole(t, d, RoleAdmin, "/fleet/updates").Body.String()
	if !strings.Contains(body, `action="/fleet/updates/resume"`) || strings.Contains(body, "Resume blocked") {
		t.Error("an unblocked pause keeps its Resume button")
	}
}

func TestFleetUpdatesViewerSeesWhyResumeIsBlocked(t *testing.T) {
	v := updatesView()
	v.Active.ResumeBlocked = resumeBlockedText
	d, _ := rolloutDeps(t, v)
	if body := fleetGetAsViewer(t, d, "/fleet/updates").Body.String(); !strings.Contains(body, "canary web-1 failed") {
		t.Error("viewer does not see the reason")
	}
}

func TestFleetUpdatesResumeRefusalRendersInlineAs400(t *testing.T) {
	d, ro := rolloutDeps(t, updatesView())
	ro.err = rolloutTestErr(resumeBlockedText)
	rr := fleetAdminPost(t, d, "/fleet/updates/resume", url.Values{})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "canary web-1 failed: retry it (trinetra fleet rollout retry web-1)") {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
}
