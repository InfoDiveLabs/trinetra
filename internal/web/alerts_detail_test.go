package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestAlertDetailFragment(t *testing.T) {
	e := alertHookEnv(t, newFakeManager())
	path := "/alerts/detail?key=" + url.QueryEscape(alertHookKey)
	rr := e.get(RoleResponder, path)
	body := rr.Body.String()
	if rr.Code != http.StatusOK || strings.Contains(body, "<html") {
		t.Fatalf("status %d:\n%s", rr.Code, body)
	}
	for _, want := range []string{"Disk full", `<span class="mono note">disk:/ data</span>`, "critical", "disk:/ data = 95 &gt;= 90", "5m ago", "Telegram", "fired", ">Ack<", "data-drawer-close"} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Old alert") {
		t.Errorf("events of another key are shown")
	}
	if b := e.get(RoleViewer, path).Body.String(); strings.Contains(b, ">Ack<") || strings.Contains(b, "/ack") {
		t.Errorf("a viewer sees Ack:\n%s", b)
	}
	rr = e.get(RoleViewer, "/alerts/detail?key=nope")
	if rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "This alert is no longer in history.") {
		t.Errorf("unknown key: %d %s", rr.Code, rr.Body.String())
	}
	if rr := e.get(RoleViewer, "/alerts/detail"); rr.Code != http.StatusNotFound {
		t.Errorf("no key: %d", rr.Code)
	}
	hist := e.get(RoleViewer, "/alerts/detail?key=old%3Aalert")
	if hist.Code != http.StatusOK || !strings.Contains(hist.Body.String(), "Old alert") || strings.Contains(hist.Body.String(), "Ack") {
		t.Errorf("history-only alert: %d\n%s", hist.Code, hist.Body.String())
	}
}

func TestAlertDetailEscapesTitle(t *testing.T) {
	e := alertHookEnv(t, newFakeManager(), protocol.AlertRecord{Key: "k", Title: "<img src=x>\u202e", Severity: "warning", Time: time.Now().Unix(), Source: "<b>r</b>"})
	b := e.get(RoleAdmin, "/alerts/detail?key=k").Body.String()
	if strings.Contains(b, "<img") || strings.Contains(b, "<b>r</b>") {
		t.Errorf("unescaped host text:\n%s", b)
	}
}

func TestAlertRowsOpenDetail(t *testing.T) {
	e := alertHookEnv(t, newFakeManager())
	body := e.get(RoleViewer, "/alerts").Body.String()
	if n := strings.Count(body, `data-alert-key="`); n != 3 {
		t.Errorf("%d rows open the detail, want 3 (1 firing, 2 history)", n)
	}
	if !strings.Contains(body, `data-alert-key="disk:/ data"`) || !strings.Contains(body, `href="/alerts?alert=disk%3A%2F&#43;data"`) {
		t.Errorf("rows lack the key or the deep link:\n%s", body)
	}
	hist := body[strings.Index(body, "Recent history"):]
	if strings.Contains(hist, "card-actions") {
		t.Errorf("history rows have an actions cell")
	}
}

func TestAlertDetailNamesThePluginSourceAndKeepsTheKeyLast(t *testing.T) {
	up := demoStatus()
	up.ID, up.Manifest.ID, up.Manifest.Name = "uptime", "uptime", "Uptime"
	m := newFakeManager(up)
	m.offers = []plugin.SlotOffer{navOffer("uptime", "checks", "Checks", "monitor", "", 0)}
	e := alertHookEnv(t, m, protocol.AlertRecord{Key: "plugin.uptime.check.db.down", Title: "db is down", Severity: "critical", Time: time.Now().Unix(), Source: "plugin:uptime"})
	b := e.get(RoleAdmin, "/alerts/detail?key=plugin.uptime.check.db.down").Body.String()
	if !strings.Contains(b, `<dt>Source</dt><dd><a href="/p/uptime/checks">Uptime</a></dd>`) {
		t.Errorf("the source is not a link to the plugin page:\n%s", b)
	}
	if strings.Contains(b, "<dt>Reason</dt>") || strings.Contains(b, "plugin:uptime") {
		t.Error("the plugin id is shown as a reason")
	}
	if strings.Index(b, `>Key</dt>`) < strings.Index(b, "<dt>Since</dt>") {
		t.Error("the internal key should sit below the facts an operator reads")
	}
}
