package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// TestAlertsPageListsLogEvents pins the core TDD obligation: a populated alert log.
func TestAlertsPageListsLogEvents(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{history: []protocol.AlertRecord{
		{Time: 1700000000, Key: "disk:/", Title: "Filesystem almost full", Severity: "critical", Kind: "fire", Source: "disk:/", Delivered: true, DeliveredTo: []string{"Telegram"}},
		{Time: 1700000100, Key: "disk:/", Title: "Filesystem almost full", Severity: "critical", Kind: "recover", Source: "disk:/"},
	}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{"Filesystem almost full", "Telegram", "recovered", "fired"} {
		if !strings.Contains(body, want) {
			t.Errorf("alerts page missing %q:\n%s", want, body)
		}
	}
}

func TestAlertsPageEscapesHistoryTitleOnce(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{history: []protocol.AlertRecord{
		{Time: 1700000000, Key: "collector:services", Title: `exec: "sudo": <x> & it's`, Severity: "warning", Kind: "fire", Source: "anomaly"},
	}}
	h := newHandler(d)
	req := seedSignedInRequest(t, newUserStore(d.StateDir), newSessionStore(d.StateDir), RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	body := rr.Body.String()
	if !strings.Contains(body, "exec: &#34;sudo&#34;: &lt;x&gt; &amp; it&#39;s") {
		t.Errorf("alerts page did not escape the history title exactly once:\n%s", body)
	}
	if strings.Contains(body, "&amp;#34;") || strings.Contains(body, "<x>") {
		t.Errorf("alerts page double- or un-escaped the history title:\n%s", body)
	}
}

// TestAlertHistoryRowsUsesMasterLocalZone pins that finding I1's second half.
func TestAlertHistoryRowsUsesMasterLocalZone(t *testing.T) {
	withLocalTZ(t, "Asia/Kolkata")
	rows := alertHistoryRows("", []protocol.AlertRecord{{Time: 1893456000, Key: "disk:/"}})
	if len(rows) != 1 {
		t.Fatalf("alertHistoryRows returned %d rows, want 1", len(rows))
	}
	want := silenceTimeText(1893456000)
	if rows[0].When != want {
		t.Errorf("alertHistoryRows When = %q, want %q (silenceTimeText's own output)", rows[0].When, want)
	}
	if !strings.Contains(rows[0].When, "IST") {
		t.Errorf("alertHistoryRows When missing IST zone abbreviation, got %q", rows[0].When)
	}
}

// TestAlertsPageMemoizesActiveAlerts pins that GET /alerts must call
// apiFor(r,d).ActiveAlerts() at most ONCE per request.
func TestAlertsPageMemoizesActiveAlerts(t *testing.T) {
	d, _, _ := configTestDeps(t)
	counting := newCountingAPI(fakeAPI{active: []protocol.AlertRecord{{Key: "disk:/", Time: 1700000000}}})
	d.API = counting
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	if got := counting.activeAlertsCallCount(); got != 1 {
		t.Errorf("ActiveAlerts() calls while rendering /alerts = %d, want 1 (topbarStatus/navCountsFor/buildAlertsPageData must share the request memo)", got)
	}
}

// TestAlertsPageMissingLogRendersEmptyNot500 pins the "no history -> empty,
// never 500" requirement when the control socket reports an empty history.
func TestAlertsPageMissingLogRendersEmptyNot500(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "No alert history yet") {
		t.Errorf("body missing empty-state message:\n%s", rr.Body.String())
	}
}

// TestAlertsPageGarbageLogRendersEmptyNot500 pins the same contract when the
// control socket read fails (degrades to nil history), never a 500.
func TestAlertsPageGarbageLogRendersEmptyNot500(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{histErr: errTestActiveAlerts}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "No alert history yet") {
		t.Errorf("body missing empty-state message:\n%s", rr.Body.String())
	}
}

// TestAlertsPageListsActiveAlerts pins the "Firing" panel: an active, unacked alert (via
// the control socket) renders with an Ack button for an admin.
func TestAlertsPageListsActiveAlerts(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{active: []protocol.AlertRecord{{Key: "disk:/", Time: 1700000000, Source: "disk:/ = 91.0 >= threshold 90.0"}}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{"disk:/", "threshold 90.0", `action="/alerts/`, ">Ack<"} {
		if !strings.Contains(body, want) {
			t.Errorf("alerts page missing %q:\n%s", want, body)
		}
	}
}

func TestAlertsPageShowsPluginAlertTitle(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{active: []protocol.AlertRecord{{Key: "plugin.uptime.check.deadport.down", Time: 1700000000, Source: "plugin:uptime", Title: "deadport is down"}}}
	h := newHandler(d)
	req := seedSignedInRequest(t, newUserStore(d.StateDir), newSessionStore(d.StateDir), RoleAdmin, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if !strings.Contains(rr.Body.String(), "<b>deadport is down</b>") {
		t.Fatalf("title not shown:\n%s", rr.Body.String())
	}
}

// TestAlertsPageViewerHasNoAckButton pins that a viewer sees active alerts
// but no Ack action (ack is admin-only).
func TestAlertsPageViewerHasNoAckButton(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{active: []protocol.AlertRecord{{Key: "disk:/", Time: 1700000000, Source: "x"}}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), ">Ack<") {
		t.Error("viewer should not see an Ack button")
	}
}

// TestAlertsAckRoundTripsToAlertState pins the core ack obligation: POSTing ack acks the
// named active alert THROUGH the control socket.
func TestAlertsAckRoundTripsToAlertState(t *testing.T) {
	d, _, _ := configTestDeps(t)
	var ackedKey string
	ackCalled := false
	d.API = fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1700000000, Source: "x"}},
		ackAlert: func(k string) error { ackCalled = true; ackedKey = k; return nil },
	}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)

	param := credentialParam([]byte("disk:/"))
	rr := postForm(h, "/alerts/"+param+"/ack", nil, cookie, csrf)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}

	if !ackCalled {
		t.Fatal("AckAlert was never called through the control socket")
	}
	if ackedKey != "disk:/" {
		t.Errorf("AckAlert called with key %q, want %q", ackedKey, "disk:/")
	}

	recs := readAuditRecords(t, d.StateDir)
	found := false
	for _, r := range recs {
		if r.Action == "alert.ack" && r.Key == "disk:/" {
			found = true
			if r.User != "root" {
				t.Errorf("audit user = %q, want root", r.User)
			}
		}
	}
	if !found {
		t.Errorf("no alert.ack audit record, got: %+v", recs)
	}
}

// TestAlertsUnackRoundTripsToAlertState is TestAlertsAckRoundTripsToAlertState's unack
// counterpart (self scope).
func TestAlertsUnackRoundTripsToAlertState(t *testing.T) {
	d, _, _ := configTestDeps(t)
	var unackedKey string
	unackCalled := false
	d.API = fakeAPI{
		active:     []protocol.AlertRecord{{Key: "disk:/", Time: 1700000000, Source: "x", Acked: true}},
		unackAlert: func(k string) error { unackCalled = true; unackedKey = k; return nil },
	}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)

	param := credentialParam([]byte("disk:/"))
	rr := postForm(h, "/alerts/"+param+"/unack", nil, cookie, csrf)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body: %s", rr.Code, rr.Body.String())
	}
	if !unackCalled {
		t.Fatal("UnackAlert was never called through the control socket")
	}
	if unackedKey != "disk:/" {
		t.Errorf("UnackAlert called with key %q, want disk:/", unackedKey)
	}
	recs := readAuditRecords(t, d.StateDir)
	found := false
	for _, r := range recs {
		if r.Action == "alert.unack" && r.Key == "disk:/" {
			found = true
			if r.User != "root" {
				t.Errorf("audit user = %q, want root", r.User)
			}
		}
	}
	if !found {
		t.Errorf("no alert.unack audit record, got: %+v", recs)
	}
}

// TestAlertsAckUnknownKeyNotFound pins that acking a key with no active
// alert 404s rather than silently creating one.
func TestAlertsAckUnknownKeyNotFound(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)

	rr := postForm(h, "/alerts/"+credentialParam([]byte("ghost"))+"/ack", nil, cookie, csrf)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body: %s", rr.Code, rr.Body.String())
	}
}

// TestAlertsAckMissingStateFileNotFound pins that when alerting has never fired (no active
// alerts over the socket) an ack degrades to "no active alert" (404), not a 500.
func TestAlertsAckMissingStateFileNotFound(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)

	rr := postForm(h, "/alerts/"+credentialParam([]byte("disk:/"))+"/ack", nil, cookie, csrf)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body: %s", rr.Code, rr.Body.String())
	}
}

// TestAlertsRouteViewerGatedAckAdminOnly pins RBAC: /alerts itself is viewer+ (anon
// redirects to /login), while ack is admin-only (viewer gets 403).
func TestAlertsRouteViewerGatedAckAdminOnly(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{active: []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)

	anonRR := httptest.NewRecorder()
	h.ServeHTTP(anonRR, httptest.NewRequest(http.MethodGet, "/alerts", nil))
	if anonRR.Code != http.StatusFound {
		t.Errorf("GET /alerts anon status = %d, want 302", anonRR.Code)
	}

	viewerReq := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	viewerRR := httptest.NewRecorder()
	h.ServeHTTP(viewerRR, viewerReq)
	if viewerRR.Code != http.StatusOK {
		t.Errorf("GET /alerts as viewer status = %d, want 200", viewerRR.Code)
	}

	_, viewerCookie, viewerCSRF := seedViewerWithCSRF(t, users, sessions)
	ackRR := postForm(h, "/alerts/"+credentialParam([]byte("disk:/"))+"/ack", nil, viewerCookie, viewerCSRF)
	if ackRR.Code != http.StatusForbidden {
		t.Errorf("POST ack as viewer status = %d, want 403, body: %s", ackRR.Code, ackRR.Body.String())
	}
}

// seedViewerWithCSRF mirrors seedAdmin (handlers_users_test.go) for a viewer-role account.
func seedViewerWithCSRF(t *testing.T, users UserStore, sessions SessionStore) (*User, *http.Cookie, string) {
	t.Helper()
	u := &User{ID: mustNewUserID(t), Name: "viewer", Role: RoleViewer, Created: 1}
	if err := users.Put(u); err != nil {
		t.Fatalf("seed viewer Put: %v", err)
	}
	sess, err := sessions.New(u.ID, time.Hour)
	if err != nil {
		t.Fatalf("sessions.New: %v", err)
	}
	return u, &http.Cookie{Name: sessionCookieName, Value: sess.ID}, sess.CSRF
}

// ---- remote node ack/unack ----------------------------------------

// nodeScopedAlertsDeps builds a master Deps with a single fleet node (child1) whose roster
// State is childState -- "online" for a connected node, anything else.
func nodeScopedAlertsDeps(t *testing.T, childState string, child fakeAPI) Deps {
	t.Helper()
	fleet := &fakeFleet{
		status: core.FleetStatus{Role: config.RoleMaster},
		nodes: []protocol.NodeSummary{
			{ID: protocol.SelfNodeID, Self: true, State: "online"},
			{ID: "child1", Name: "child-one", State: childState},
		},
	}
	return fleetTestDeps(t, masterFakeAPI(fleet, map[string]core.API{"child1": child}))
}

// TestNodeScopedAlertsAckSucceedsWhenNodeConnected pins the core remote-ack obligation: a
// connected node's Ack button is enabled, and clicking it.
func TestNodeScopedAlertsAckSucceedsWhenNodeConnected(t *testing.T) {
	var ackCalled bool
	var ackedKey string
	child := fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}},
		ackAlert: func(k string) error { ackCalled = true; ackedKey = k; return nil },
	}
	d := nodeScopedAlertsDeps(t, "online", child)
	body, h, cookie := fleetAdminSessionGet(t, d, "/n/child1/alerts")
	if strings.Contains(body, "node is not connected") {
		t.Fatalf("connected node's alerts page still shows the disabled reason:\n%s", body)
	}

	values := formValuesForButton(t, body, "", "")
	rr := postForm(h, "/n/child1/alerts/"+credentialParam([]byte("disk:/"))+"/ack", values, cookie, values.Get("csrf_token"))
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303, body: %s", rr.Code, rr.Body.String())
	}
	if loc := rr.Header().Get("Location"); loc != "/n/child1/alerts" {
		t.Errorf("redirect Location = %q, want /n/child1/alerts", loc)
	}
	if !ackCalled {
		t.Fatal("child1's AckAlert was never called")
	}
	if ackedKey != "disk:/" {
		t.Errorf("AckAlert called with key %q, want disk:/", ackedKey)
	}
}

// TestNodeScopedAlertsAckDisabledWhenNodeOffline pins the disabled side: an offline node's
// active-alert row has no live Ack form at all.
func TestNodeScopedAlertsAckDisabledWhenNodeOffline(t *testing.T) {
	child := fakeAPI{active: []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}}}
	d := nodeScopedAlertsDeps(t, "down", child)
	body, _, _ := fleetAdminSessionGet(t, d, "/n/child1/alerts")

	if !strings.Contains(body, `disabled title="node is not connected">node is not connected<`) {
		t.Errorf("offline node's alerts page missing the disabled Ack button:\n%s", body)
	}
	if strings.Contains(body, `action="/n/child1/alerts/`) {
		t.Errorf("offline node's alerts page must not render a live Ack form action:\n%s", body)
	}
}

// TestNodeScopedAlertsAckFailureFlashesRemoteOffline pins the redirect+flash contract for a
// remote ack that fails: a race where the node drops between page load and the POST.
func TestNodeScopedAlertsAckFailureFlashesRemoteOffline(t *testing.T) {
	child := fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}},
		ackAlert: func(string) error { return errors.New(nodeNotConnectedReason) },
	}
	// Roster says "online" so the button renders live -- the failure is simulated purely via
	// AckAlert's own returned error.
	d := nodeScopedAlertsDeps(t, "online", child)
	body, h, cookie := fleetAdminSessionGet(t, d, "/n/child1/alerts")
	values := formValuesForButton(t, body, "", "")

	rr := postForm(h, "/n/child1/alerts/"+credentialParam([]byte("disk:/"))+"/ack", values, cookie, values.Get("csrf_token"))
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303, body: %s", rr.Code, rr.Body.String())
	}
	if loc := rr.Header().Get("Location"); loc != "/n/child1/alerts?flash=remote-offline" {
		t.Errorf("redirect Location = %q, want .../n/child1/alerts?flash=remote-offline", loc)
	}
}

// TestNodeScopedAlertsAckPostMissingCSRFForbidden pins that a node-scoped ack POST still
// requires CSRF -- withNodeRouter's new POST exception.
func TestNodeScopedAlertsAckPostMissingCSRFForbidden(t *testing.T) {
	child := fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}},
		ackAlert: func(string) error { t.Fatal("AckAlert must not be called without a valid CSRF token"); return nil },
	}
	d := nodeScopedAlertsDeps(t, "online", child)
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, _ := seedAdmin(t, "root", users, sessions)

	rr := postForm(h, "/n/child1/alerts/"+credentialParam([]byte("disk:/"))+"/ack", nil, cookie, "")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403, body: %s", rr.Code, rr.Body.String())
	}
}

// TestNodeScopedAlertsAckPostViewerForbidden pins that a node-scoped ack
// POST is still admin-only.
func TestNodeScopedAlertsAckPostViewerForbidden(t *testing.T) {
	child := fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}},
		ackAlert: func(string) error { t.Fatal("AckAlert must not be called by a viewer"); return nil },
	}
	d := nodeScopedAlertsDeps(t, "online", child)
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedViewerWithCSRF(t, users, sessions)

	rr := postForm(h, "/n/child1/alerts/"+credentialParam([]byte("disk:/"))+"/ack", nil, cookie, csrf)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403, body: %s", rr.Code, rr.Body.String())
	}
}

// TestNodeScopedPostToOtherPathsStillRefused pins that the new POST exception in
// withNodeRouter is narrow.
func TestNodeScopedPostToOtherPathsStillRefused(t *testing.T) {
	child := fakeAPI{}
	d := nodeScopedAlertsDeps(t, "online", child)
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, csrf := seedAdmin(t, "root", users, sessions)

	for _, target := range []string{
		"/n/child1/api/container/logs",
		"/n/child1/alerts",
		"/n/child1/alerts/somekey/ack/extra",
		"/n/child1/fleet/managed",
	} {
		t.Run(target, func(t *testing.T) {
			rr := postForm(h, target, nil, cookie, csrf)
			if rr.Code != http.StatusNotFound {
				t.Errorf("POST %s status = %d, want 404, body: %s", target, rr.Code, rr.Body.String())
			}
		})
	}
}

// TestAlertsAckRequiresCSRF pins that an admin POST without a valid CSRF
// token is rejected, matching every other mutation route.
func TestAlertsAckRequiresCSRF(t *testing.T) {
	d, _, _ := configTestDeps(t)
	ackCalled := false
	d.API = fakeAPI{
		active:   []protocol.AlertRecord{{Key: "disk:/", Time: 1, Source: "x"}},
		ackAlert: func(k string) error { ackCalled = true; return nil },
	}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	_, cookie, _ := seedAdmin(t, "root", users, sessions)

	rr := postForm(h, "/alerts/"+credentialParam([]byte("disk:/"))+"/ack", nil, cookie, "")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403, body: %s", rr.Code, rr.Body.String())
	}
	if ackCalled {
		t.Error("alert should not have been acked without a valid CSRF token")
	}
}
