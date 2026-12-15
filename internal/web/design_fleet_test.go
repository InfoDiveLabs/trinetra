package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFleetCountTilesAreToneOnlyWhenNonZero(t *testing.T) {
	healthy := []protocol.NodeSummary{{ID: protocol.SelfNodeID, Name: "self", Self: true, State: "online"}, {ID: "web1", Name: "web1", State: "online"}}
	e := &pluginEnv{t: t, d: fleetMasterDeps(t, healthy)}
	e.h, e.users, e.sessions = newHandler(e.d), newUserStore(e.d.StateDir), newSessionStore(e.d.StateDir)
	body := e.get(RoleAdmin, "/fleet").Body.String()
	for _, label := range []string{"Down", "Behind (lagging + stale)"} {
		m := regexp.MustCompile(`<a class="([^"]*)" href="/fleet\?state=[a-z]+"><div class="n">0</div><div class="lb">` + regexp.QuoteMeta(label)).FindStringSubmatch(body)
		if m == nil || m[1] != "count" {
			t.Errorf("%s tile with a zero count is %v, want a plain count", label, m)
		}
	}
	e = &pluginEnv{t: t, d: fleetMasterDeps(t, fleetFiveNodeRoster())}
	e.h, e.users, e.sessions = newHandler(e.d), newUserStore(e.d.StateDir), newSessionStore(e.d.StateDir)
	body = e.get(RoleAdmin, "/fleet").Body.String()
	if !strings.Contains(body, `<a class="count bad" href="/fleet?state=down"><div class="n">1</div>`) || !strings.Contains(body, `<a class="count warnc" href="/fleet?state=lagging"><div class="n">1</div>`) {
		t.Error("a non-zero Down or Behind lost its tone")
	}
}

func TestResolvedIncidentSeverityIsMuted(t *testing.T) {
	open := core.Incident{ID: "inc1", Title: "disk full on db1", Severity: "critical", State: "firing", Opened: 1000}
	done := core.Incident{ID: "inc2", Title: "swap high on web1", Severity: "critical", State: "resolved", Opened: 1000, Resolved: 2000}
	d := fleetAdminDeps(t, &fakeFleet{incidents: []core.Incident{open, done}})
	body := fleetGetAsViewer(t, d, "/fleet/incidents").Body.String()
	if !strings.Contains(body, `<span class="badge crit">critical</span>`) {
		t.Error("a firing critical incident lost its tone")
	}
	if n := strings.Count(body, `<span class="badge">critical</span>`); n != 1 {
		t.Errorf("muted critical badges = %d, want 1 for the resolved incident", n)
	}
}
