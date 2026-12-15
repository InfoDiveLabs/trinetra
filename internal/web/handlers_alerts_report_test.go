package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestAlertsPageLabelsReportsNotFired(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{history: []protocol.AlertRecord{
		{Time: 1700000000, Key: "plugin.digest.report", Title: "Weekly digest", Severity: "info", Kind: "report", Source: "plugin:digest"},
	}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	req := seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/alerts")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	body := rr.Body.String()
	if !strings.Contains(body, "Weekly digest") || !strings.Contains(body, `<div class="note">report</div>`) || strings.Contains(body, `<div class="note">fired</div>`) {
		t.Fatalf("report row not labelled as a report:\n%s", body)
	}
}
