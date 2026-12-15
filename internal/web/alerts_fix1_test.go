package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func nodeAlertEnv(t *testing.T, m *fakeManager) *pluginEnv {
	t.Helper()
	d := fleetMasterDeps(t, fleetFiveNodeRoster())
	api := fakeAPI{active: []protocol.AlertRecord{{Key: alertHookKey, Title: "Disk full", Severity: "critical", Time: time.Now().Unix(), Source: "s"}}}
	d.NodeAPI = func(string) core.API { return api }
	d.Plugins = func() plugin.Manager { return m }
	return &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
}

func TestChildOnlyPluginGetsAlertSectionOnItsNode(t *testing.T) {
	m := newFakeManager()
	m.offers = []plugin.SlotOffer{{PluginID: "kid", PluginName: "Kid", Slot: manifest.SlotAlertSection, SlotID: "k", Title: "K", MinRole: manifest.RoleViewer}}
	e := nodeAlertEnv(t, m)
	b := e.get(RoleViewer, "/n/web1/alerts/detail?key="+url.QueryEscape(alertHookKey)).Body.String()
	if !strings.Contains(b, `hx-get="/n/web1/plugins/slot?`) || !strings.Contains(b, "plugin=kid") {
		t.Errorf("the child's section is not offered under the node prefix:\n%s", b)
	}
	if len(m.slotNodes) == 0 || m.slotNodes[len(m.slotNodes)-1] != "web1" {
		t.Errorf("offers asked of node %v", m.slotNodes)
	}
}

func TestActiveInfoAlertShowsAsInfo(t *testing.T) {
	e := alertHookEnv(t, newFakeManager(), protocol.AlertRecord{Key: "k", Title: "FYI", Severity: "info", Time: time.Now().Unix(), Source: "s"})
	b := e.get(RoleAdmin, "/alerts/detail?key=k").Body.String()
	if !strings.Contains(b, ">info</span>") || strings.Contains(b, ">warning</span>") {
		t.Errorf("severity not info:\n%s", b)
	}
}

func TestAlertDetailStripsBidiAndControl(t *testing.T) {
	e := alertHookEnv(t, newFakeManager(), protocol.AlertRecord{Key: "k", Title: "ab‮cd\u0085ef", Severity: "warning", Time: time.Now().Unix(), Source: "re⁦son\u0007"})
	b := e.get(RoleAdmin, "/alerts/detail?key=k").Body.String()
	for _, bad := range []string{"‮", "\u0085", "⁦", "\u0007"} {
		if strings.Contains(b, bad) {
			t.Errorf("detail carries %q", bad)
		}
	}
	if !strings.Contains(b, "abcdef") {
		t.Errorf("title lost:\n%s", b)
	}
	m := newFakeManager(noiseStatus())
	e = alertHookEnv(t, m, protocol.AlertRecord{Key: "k", Title: "ab‮cd\u0085ef", Severity: "warning", Time: time.Now().Unix(), Source: "s"})
	d := e.get(RoleAdmin, "/plugins/confirm?plugin=noise&action=note&target=k").Body.String()
	if !strings.Contains(d, "<b>alert abcdef</b>") || strings.Contains(d, "‮") {
		t.Errorf("dialog title:\n%s", d)
	}
	rr := e.post(RoleAdmin, "/plugins/action", map[string][]string{"plugin": {"noise"}, "action": {"note"}, "confirmed": {"1"}, "param.target": {"k"}})
	if !strings.Contains(rr.Body.String(), "<b>alert abcdef</b>") || strings.Contains(rr.Body.String(), "‮") {
		t.Errorf("outcome title:\n%s", rr.Body.String())
	}
}

func TestOfflineNodeAlertsAgree(t *testing.T) {
	m := newFakeManager(noiseStatus())
	m.hooksFn = alertHooks
	e := nodeAlertEnv(t, m)
	detail := e.get(RoleAdmin, "/n/db1/alerts/detail?key="+url.QueryEscape(alertHookKey)).Body.String()
	page := e.get(RoleAdmin, "/n/db1/alerts").Body.String()
	for name, b := range map[string]string{"detail": detail, "page": page} {
		if !strings.Contains(b, nodeNotConnectedReason) || !strings.Contains(b, "disabled") {
			t.Errorf("%s: Ack is not disabled with the reason", name)
		}
		if strings.Contains(b, "action=note") {
			t.Errorf("%s shows a plugin action on a node that is not connected", name)
		}
	}
	for _, r := range m.hooksReqs {
		if r.Object == "alert" {
			t.Errorf("hooks asked of an offline node: %+v", r)
		}
	}
}
