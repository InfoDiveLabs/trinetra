package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

func hostPageBody(t *testing.T, info core.HostInfoView) string {
	t.Helper()
	d := dashboardTestDeps(t)
	d.API = fakeAPI{snap: dashboardTestView(), hostInfo: info}
	h := newHandler(d)
	users := newUserStore(d.StateDir)
	sessions := newSessionStore(d.StateDir)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, seedSignedInRequest(t, users, sessions, RoleViewer, http.MethodGet, "/host"))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /host status = %d", rr.Code)
	}
	return rr.Body.String()
}

func TestHostPageShowsZFSSection(t *testing.T) {
	body := hostPageBody(t, core.HostInfoView{Hostname: "nas", ZFSPools: []core.HostZPoolView{
		{Name: "tank", Health: "DEGRADED", SizeBytes: 10 << 40, AllocBytes: 4 << 40, FreeBytes: 6 << 40, CapPct: 40, FragPct: 7, LastScrubUnix: 1733616000},
		{Name: "fresh", Health: "ONLINE", SizeBytes: 1 << 30},
		{Name: "busy", Health: "ONLINE", Scrubbing: true},
	}})
	for _, want := range []string{"ZFS pools", "tank", "DEGRADED", `badge crit`, "10.0 TiB", "40%", "2024-12-08", "never", "in progress"} {
		if !strings.Contains(body, want) {
			t.Errorf("host page missing %q", want)
		}
	}
}

func TestHostPageOmitsZFSSectionWithoutPools(t *testing.T) {
	body := hostPageBody(t, core.HostInfoView{Hostname: "nas"})
	if strings.Contains(body, "ZFS pools") {
		t.Error("ZFS section rendered with no pools")
	}
}
