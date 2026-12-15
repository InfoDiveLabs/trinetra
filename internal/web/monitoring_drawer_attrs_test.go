package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMonitoringContainerRowDrawerAttrs(t *testing.T) {
	d := enrollTestDeps(t)
	d.API = fakeAPI{monitoring: MonitoringView{
		ContainerStatsEnabled: true,
		Containers: []MonitoringContainerView{
			{Name: "live", State: "running"},
			{Name: "idle", State: "running", Paused: true},
		},
	}}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/monitoring"))
	body := rr.Body.String()
	if !strings.Contains(body, `data-name="idle" data-state="running" data-paused="true" data-stats="true"`) {
		t.Errorf("paused row attrs missing:\n%s", body)
	}
	if !strings.Contains(body, `data-name="live" data-state="running" data-stats="true"`) {
		t.Errorf("live row attrs wrong")
	}
}
