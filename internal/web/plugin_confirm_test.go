package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func ticketedStatus(perm manifest.Permission, verb string) plugin.Status {
	st := demoStatus()
	st.Manifest.Permissions = append(st.Manifest.Permissions, perm)
	st.Manifest.PermScopes = map[manifest.Permission]manifest.PermScope{perm: {Verbs: []string{verb}}}
	st.Granted = st.Manifest.Permissions
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions,
		manifest.ActionDecl{ID: "act", Label: "Do it", Confirm: "<i>sure?</i>", MinRole: manifest.RoleAdmin, Mutating: true, Permission: perm, Verb: verb})
	st.Manifest.Contributes.Slots = append(st.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "sec", Title: "Sec", MinRole: manifest.RoleViewer})
	return st
}

func actionSlotEnv(t *testing.T, perm manifest.Permission, verb string) (*pluginEnv, *fakeManager) {
	m := newFakeManager(ticketedStatus(perm, verb))
	m.offers = []plugin.SlotOffer{{PluginID: "demo", PluginName: "Demo Plugin", Slot: manifest.SlotContainerSection, SlotID: "sec", Title: "Sec", MinRole: manifest.RoleViewer}}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "act"}}}}, nil
	}
	e := newPluginEnv(t, m)
	cfg := config.Default()
	cfg.Name = "attic-pi"
	e.d.Cfg = func() *config.Config { return cfg }
	e.h = newHandler(e.d)
	return e, m
}

type sessionRig struct {
	e    *pluginEnv
	c    *http.Cookie
	csrf string
}

func (e *pluginEnv) as(role Role) sessionRig {
	req := seedSignedInRequest(e.t, e.users, e.sessions, role, http.MethodGet, "/")
	c := req.Cookies()[0]
	sess, _ := e.sessions.Get(c.Value)
	return sessionRig{e: e, c: c, csrf: sess.CSRF}
}

func (s sessionRig) get(target string) string {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.AddCookie(s.c)
	rr := httptest.NewRecorder()
	s.e.h.ServeHTTP(rr, req)
	return rr.Body.String()
}

func (s sessionRig) post(target string, vals map[string][]string) *httptest.ResponseRecorder {
	vals["csrf_token"] = []string{s.csrf}
	return s.e.postRaw(s.c, target, vals)
}

const slotURL = "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec&container=web-1"

func TestHostRenderedConfirmation(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	body := e.get(RoleAdmin, slotURL).Body.String()
	mustContain(t, body, "This runs <code>docker.control restart</code> on <b>web-1</b> (node <b>attic-pi</b>).", "&lt;i&gt;sure?&lt;/i&gt;")
	if a, b := strings.Index(body, "This runs"), strings.Index(body, "&lt;i&gt;sure?"); a < 0 || b < a {
		t.Errorf("host text must precede the plugin's: %d %d", a, b)
	}
	mustNotContain(t, body, "<i>sure?</i>")
}

func TestTicketedActionHiddenFromResponder(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	body := e.get(RoleResponder, slotURL).Body.String()
	mustNotContain(t, body, `action="/plugins/action"`, "This runs")
	mustContain(t, body, "admin")
}

func TestTicketedActionPostNeedsAdmin(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	if rr := e.post(RoleResponder, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}}); rr.Code != http.StatusForbidden || len(m.actions) != 0 {
		t.Errorf("responder: %d", rr.Code)
	}
}

func nonceFrom(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `name="nonce" value="`)
	if i < 0 {
		t.Fatalf("no nonce in:\n%s", body)
	}
	rest := body[i+len(`name="nonce" value="`):]
	return rest[:strings.Index(rest, `"`)]
}

func TestActionRefusalIsShown(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, fmt.Errorf("%w: restart is already running on web-1", protocol.ErrBusy)
	}
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(slotURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"web-1"}, "nonce": {n}})
	mustContain(t, rr.Body.String(), "already running on web-1")
	if a := readAuditActions(t, e.d.StateDir); !strings.Contains(a, "docker.control restart web-1") {
		t.Errorf("audit: %s", a)
	}
}

func TestActionNonceRefusesReplay(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(slotURL))
	f := map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"web-1"}, "nonce": {n}}
	if rr := a.post("/plugins/action", f); rr.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("first: %d", rr.Code)
	}
	if rr := a.post("/plugins/action", f); rr.Code != http.StatusConflict || len(m.actions) != 1 {
		t.Fatalf("replay: %d actions %d", rr.Code, len(m.actions))
	}
	f["nonce"] = []string{""}
	if rr := a.post("/plugins/action", f); rr.Code != http.StatusConflict || len(m.actions) != 1 {
		t.Fatalf("no nonce: %d", rr.Code)
	}
}

func TestTypedHostErrorReprompts(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermHostPower, "reboot")
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, fmt.Errorf("%w: type the host name \"attic-pi\" to confirm", protocol.ErrTypedHost)
	}
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(slotURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {n}, "typed_host": {"nope"}, "container": {"web-1"}})
	body := rr.Body.String()
	mustContain(t, body, "type the host name", `name="typed_host"`, `data-reauth`)
	if m.actions[0].TypedHost != "nope" {
		t.Errorf("typed host not passed: %+v", m.actions[0])
	}
	if nonceFrom(t, body) == n {
		t.Error("re-prompt reuses the spent nonce")
	}
}

func TestCriticalFormAsksForHostAndPasskey(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermHostPower, "reboot")
	body := e.get(RoleAdmin, slotURL).Body.String()
	mustContain(t, body, `name="typed_host"`, "attic-pi", `data-reauth`, "on <b>host</b>")
	e2, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	mustNotContain(t, e2.get(RoleAdmin, slotURL).Body.String(), `name="typed_host"`, "data-reauth")
}

func TestNonAuthErrorStaysGeneric(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, errors.New("LEAKY")
	}
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(slotURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {n}, "container": {"web-1"}})
	if len(m.actions) != 1 {
		t.Fatalf("action not sent: %d", rr.Code)
	}
	mustNotContain(t, rr.Body.String(), "LEAKY")
}

func formSlotEnv(t *testing.T) *pluginEnv {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "act", Fields: []protocol.FormField{{Name: "reason", Type: "text", Value: "cache"}}}}}}, nil
	}
	return e
}

func TestFormInContainerSlotConfirmsContainer(t *testing.T) {
	e := formSlotEnv(t)
	mustContain(t, e.get(RoleAdmin, "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec&container=db").Body.String(), "on <b>db</b>")
	body := e.get(RoleAdmin, "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec").Body.String()
	mustContain(t, body, "on <b>host</b>")
	mustNotContain(t, body, "the target you enter")
}

func TestRepromptNamesNodeFromRoster(t *testing.T) {
	m := newFakeManager(ticketedStatus(manifest.PermHostPower, "reboot"))
	m.offers = []plugin.SlotOffer{{PluginID: "demo", PluginName: "Demo Plugin", Slot: manifest.SlotContainerSection, SlotID: "sec", Title: "Sec", MinRole: manifest.RoleViewer}}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "act"}}}}, nil
	}
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrTypedHost
	}
	d := fleetAdminDeps(t, &fakeFleet{nodes: []protocol.NodeSummary{{ID: "self", Name: "self", Self: true}, {ID: "n-7f", Name: "web seven", State: "online"}}})
	d.Plugins = func() plugin.Manager { return m }
	e := &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get("/n/n-7f"+slotURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {n}, "node": {"n-7f"}, "container": {"web-1"}})
	mustContain(t, rr.Body.String(), "web seven")
	mustNotContain(t, rr.Body.String(), "node <b>n-7f</b>")
}

func TestTicketedAuditRecordsOutcome(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	a := e.as(RoleAdmin)
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(slotURL))}, "container": {"web-1"}})
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrBusy
	}
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(slotURL))}, "container": {"web-1"}})
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: false, Message: "web-1 is protected"}, nil
	}
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(slotURL))}, "container": {"web-1"}})
	au := readAuditActions(t, e.d.StateDir)
	mustContain(t, au, "[sent]", "[refused]", "[sent; plugin reported failure]")
}

func TestWebInstallPassesTypedID(t *testing.T) {
	m := newFakeManager()
	e := newPluginEnv(t, m)
	if rr := e.post(RoleAdmin, "/integrations/install", map[string][]string{"ref": {"demo"}, "typed_id": {"demo"}}); rr.Code != http.StatusSeeOther || len(m.installed) != 1 || m.installed[0].TypedID != "demo" {
		t.Fatalf("%d %+v", rr.Code, m.installed)
	}
}

func TestWebSendsWhatItShowedForTicketedAction(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	var got protocol.UIActionRequest
	m.actionFn = func(r protocol.UIActionRequest) (protocol.ActionResult, error) {
		got = r
		return protocol.ActionResult{OK: true}, nil
	}
	a := e.as(RoleAdmin)
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(slotURL))}, "container": {"web-1"}})
	if got.Permission != manifest.PermDockerControl || got.Verb != "restart" || got.Target != "web-1" {
		t.Fatalf("sent %q %q %q", got.Permission, got.Verb, got.Target)
	}
}

func TestHostRunLineCarriesHostMark(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	fake := `<span class="pw-host-mark">Trinetra</span> This runs ` + "`docker.control restart`" + ` on **web-1** (node **attic-pi**).`
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: fake, Format: "lite"}},
			{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: fake}},
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "act"}},
		}}, nil
	}
	body := e.get(RoleAdmin, slotURL).Body.String()
	if n := len(hostMarkRE.FindAllString(body, -1)); n != 1 {
		t.Fatalf("want exactly the host's mark, got %d:\n%s", n, body)
	}
	mark, run := hostMarkRE.FindStringIndex(body)[0], strings.Index(body, `<div class="pw-run">`)
	if run < 0 || mark < run || mark > strings.Index(body[run:], "This runs <code>")+run {
		t.Errorf("mark is not inside the host run line: %d %d", run, mark)
	}
}

var hostMarkRE = regexp.MustCompile(`class="[^"]*pw-host-mark`)
