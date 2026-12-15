package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{perm: {Verbs: []string{verb}, Targets: []string{"all"}}}}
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

const actURL = "/plugins/confirm?plugin=demo&action=act&container=web-1"

func TestHostRenderedConfirmation(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	slot := e.get(RoleAdmin, slotURL).Body.String()
	mustContain(t, slot, `href="/plugins/confirm?action=act&amp;container=web-1&amp;plugin=demo"`)
	mustNotContain(t, slot, "This runs", "sure?", `name="nonce"`)
	body := e.as(RoleAdmin).hx(http.MethodGet, actURL, nil).Body.String()
	inOrder(t, body, "This runs <b>restart</b> on <b>web-1</b> (node <b>attic-pi</b>).", "&lt;i&gt;sure?&lt;/i&gt;")
	mustNotContain(t, body, "<i>sure?</i>")
}

func TestTicketedActionHiddenFromResponder(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	body := e.get(RoleResponder, slotURL).Body.String()
	mustNotContain(t, body, `action="/plugins/action"`, "This runs", "data-plugin-confirm")
	mustContain(t, body, "An admin runs this action.")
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
	n := nonceFrom(t, a.get(actURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"web-1"}, "nonce": {n}})
	mustContain(t, rr.Body.String(), "already running on web-1")
	if a := readAuditActions(t, e.d.StateDir); !strings.Contains(a, "docker.control restart web-1") {
		t.Errorf("audit: %s", a)
	}
}

func TestActionNonceRefusesReplay(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(actURL))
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
	n := nonceFrom(t, a.get(actURL))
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
	body := e.get(RoleAdmin, "/plugins/confirm?plugin=demo&action=act").Body.String()
	mustContain(t, body, `name="typed_host"`, "attic-pi", `data-reauth`, "on <b>host</b>")
	e2, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	mustNotContain(t, e2.get(RoleAdmin, actURL).Body.String(), `name="typed_host"`, "data-reauth")
}

func TestNonAuthErrorStaysGeneric(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, errors.New("LEAKY")
	}
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(actURL))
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
	a := e.as(RoleAdmin)
	for container, want := range map[string]string{"db": "on <b>db</b>", "": "on <b>host</b>"} {
		u := "/plugins/slot?slot=container.section&plugin=demo&slot_id=sec"
		if container != "" {
			u += "&container=" + container
		}
		fs := formsIn(a.get(u))
		if len(fs) != 1 {
			t.Fatalf("forms: %d", len(fs))
		}
		vals := map[string][]string{}
		for k, v := range fs[0].hidden {
			vals[k] = []string{v}
		}
		body := a.hx(http.MethodPost, "/plugins/confirm", vals).Body.String()
		mustContain(t, body, want)
		mustNotContain(t, body, "the target you enter")
	}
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
	n := nonceFrom(t, a.get("/plugins/confirm?plugin=demo&action=act&container=web-1&node=n-7f"))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {n}, "node": {"n-7f"}, "container": {"web-1"}})
	mustContain(t, rr.Body.String(), "web seven")
	mustNotContain(t, rr.Body.String(), "node <b>n-7f</b>")
}

func TestTicketedAuditRecordsOutcome(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	a := e.as(RoleAdmin)
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(actURL))}, "container": {"web-1"}})
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrBusy
	}
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(actURL))}, "container": {"web-1"}})
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: false, Message: "web-1 is protected"}, nil
	}
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(actURL))}, "container": {"web-1"}})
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
	a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "nonce": {nonceFrom(t, a.get(actURL))}, "container": {"web-1"}})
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
	if n := len(hostMarkRE.FindAllString(e.get(RoleAdmin, slotURL).Body.String(), -1)); n != 0 {
		t.Fatalf("a slot carries %d host marks", n)
	}
	body := e.as(RoleAdmin).hx(http.MethodGet, actURL, nil).Body.String()
	if n := len(hostMarkRE.FindAllString(body, -1)); n != 1 {
		t.Fatalf("want exactly the host's mark, got %d:\n%s", n, body)
	}
	mark, run := hostMarkRE.FindStringIndex(body)[0], strings.Index(body, `<div class="pw-run">`)
	if run < 0 || mark < run || mark > strings.Index(body[run:], "This runs <b>")+run {
		t.Errorf("mark is not inside the host run line: %d %d", run, mark)
	}
}

var hostMarkRE = regexp.MustCompile(`class="[^"]*pw-host-mark`)

func ctlStatus() plugin.Status {
	var st plugin.Status
	st.ID, st.Version, st.Trust, st.State, st.Running = "containers", "0.2.0", plugin.TrustVerified, plugin.StateEnabled, true
	perm := manifest.PermDockerControl
	st.Manifest = manifest.Manifest{
		ID: "containers", Name: "Container control", Version: "0.2.0", Publisher: "Trinetra",
		Permissions: []manifest.Permission{perm},
		PermScopes:  map[manifest.Permission]manifest.PermScope{perm: {Verbs: []string{"start", "stop", "restart"}}},
		Contributes: manifest.Contributes{
			Slots: []manifest.SlotDecl{{Slot: manifest.SlotContainerSection, ID: "sec", Title: "Sec", MinRole: manifest.RoleViewer}},
			Actions: []manifest.ActionDecl{
				{ID: "stop", Label: "Stop", Confirm: "Stopping ends every process in the container.", MinRole: manifest.RoleAdmin, Mutating: true, Permission: perm, Verb: "stop"},
				{ID: "recent", Label: "Recent actions", MinRole: manifest.RoleViewer},
			},
		},
	}
	st.Granted = []manifest.Permission{perm}
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{perm: {Verbs: []string{"start", "stop", "restart"}, Targets: []string{"ua-*"}}}}
	return st
}

func digestStatus() plugin.Status {
	st := demoStatus()
	st.ID, st.Manifest.ID, st.Manifest.Name = "digest", "digest", "Daily digest"
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions,
		manifest.ActionDecl{ID: "send-now", Label: "Send now", MinRole: manifest.RoleAdmin, Mutating: true})
	return st
}

func confirmEnv(t *testing.T, sts ...plugin.Status) (*pluginEnv, *fakeManager) {
	m := newFakeManager(sts...)
	e := newPluginEnv(t, m)
	cfg := config.Default()
	cfg.Name = "audit-host"
	e.d.Cfg = func() *config.Config { return cfg }
	e.h = newHandler(e.d)
	return e, m
}

func (s sessionRig) hx(method, target string, vals map[string][]string) *httptest.ResponseRecorder {
	var req *http.Request
	if method == http.MethodPost {
		if vals == nil {
			vals = map[string][]string{}
		}
		vals["csrf_token"] = []string{s.csrf}
		req = httptest.NewRequest(method, target, strings.NewReader(url.Values(vals).Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Header.Set("HX-Request", "true")
	req.AddCookie(s.c)
	rr := httptest.NewRecorder()
	s.e.h.ServeHTTP(rr, req)
	return rr
}

const stopURL = "/plugins/confirm?plugin=containers&action=stop&target=ua-api-gateway"

func inOrder(t *testing.T, body string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(body[at:], p)
		if i < 0 {
			t.Fatalf("%q missing or out of order in:\n%s", p, body)
		}
		at += i + len(p)
	}
}

// dialogForm posts the dialog's own form exactly as rendered.
func dialogForm(t *testing.T, body string) map[string][]string {
	t.Helper()
	fs := formsIn(body)
	if len(fs) != 1 {
		t.Fatalf("want one form in the dialog, got %d:\n%s", len(fs), body)
	}
	vals := map[string][]string{}
	for k, v := range fs[0].hidden {
		if k != "csrf_token" {
			vals[k] = []string{v}
		}
	}
	return vals
}

func TestConfirmBodyTicketed(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	rr := e.as(RoleAdmin).hx(http.MethodGet, stopURL, nil)
	body := rr.Body.String()
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, body)
	}
	inOrder(t, body, `class="pw-host-mark"`,
		"This runs <b>stop</b> on <b>ua-api-gateway</b> (node <b>audit-host</b>).",
		"Requested by the plugin <b>Container control</b> 0.2.0 (verified).",
		"The plugin says", "Stopping ends every process in the container.",
		`type="submit">Stop ua-api-gateway</button>`)
	mustContain(t, body, `<input type="hidden" name="confirmed" value="1">`, `name="nonce"`, `id="pc-title"`, `name="param.target" value="ua-api-gateway"`)
	mustNotContain(t, body, `type="checkbox"`, "plugin-slot", "Run it")
	if len(m.actions) != 0 {
		t.Fatal("opening the dialog ran the action")
	}
}

func TestConfirmBodyCritical(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermHostPower, "reboot")
	body := e.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=act", nil).Body.String()
	mustContain(t, body, `name="typed_host"`, `pw-reauth-status`, `data-reauth`, "attic-pi", "on <b>host</b>")
	f := formRE.FindString(body)
	mustContain(t, f, `data-reauth`, `name="typed_host"`)
}

func TestConfirmBodyMutatingUnticketed(t *testing.T) {
	e, _ := confirmEnv(t, digestStatus())
	body := e.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?plugin=digest&action=send-now", nil).Body.String()
	inOrder(t, body, `class="pw-host-mark"`, "This runs <b>Send now</b>.", "Requested by the plugin <b>Daily digest</b> 1.2.0 (verified).", `type="submit">Send now</button>`)
	mustContain(t, body, `name="confirmed" value="1"`)
	mustNotContain(t, body, `name="nonce"`, "The plugin says", `type="checkbox"`)
}

func TestGetConfirmNeverInvokes(t *testing.T) {
	e, m := confirmEnv(t, demoStatus())
	a := e.as(RoleViewer)
	rr := a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=ping&param.q=evil", nil)
	body := rr.Body.String()
	if rr.Code != http.StatusOK || len(m.actions) != 0 {
		t.Fatalf("GET ran the action: %d actions=%d", rr.Code, len(m.actions))
	}
	inOrder(t, body, `class="pw-host-mark"`, "This runs <b>Ping</b>.", `action="/plugins/action"`, `name="param.q" value="evil"`, `type="submit">Ping</button>`)
	if a.get("/plugins/confirm?plugin=demo&action=ping"); len(m.actions) != 0 {
		t.Fatal("no-JS GET ran the action")
	}
}

func TestNonMutatingRunsOnlyOnCSRFPost(t *testing.T) {
	e, m := confirmEnv(t, demoStatus())
	a := e.as(RoleViewer)
	if rr := e.postRaw(a.c, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"ping"}}); rr.Code != http.StatusForbidden || len(m.actions) != 0 {
		t.Fatalf("no CSRF: %d actions=%d", rr.Code, len(m.actions))
	}
	if rr := e.postRaw(a.c, "/plugins/confirm", map[string][]string{"plugin": {"demo"}, "action": {"ping"}}); rr.Code != http.StatusForbidden || len(m.actions) != 0 {
		t.Fatalf("confirm POST without CSRF: %d", rr.Code)
	}
	rr := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=ping", nil).Body.String()))
	body := rr.Body.String()
	if rr.Code != http.StatusOK || len(m.actions) != 1 || m.actions[0].Request.Action != "ping" {
		t.Fatalf("%d actions=%d\n%s", rr.Code, len(m.actions), body)
	}
	inOrder(t, body, `class="pw-host-mark"`, "Ran <b>Ping</b>", ": done.", "The plugin says", "done")
	rr = a.hx(http.MethodPost, "/plugins/confirm", map[string][]string{"plugin": {"demo"}, "action": {"ping"}})
	if rr.Code != http.StatusOK || len(m.actions) != 2 {
		t.Fatalf("form POST to confirm: %d actions=%d", rr.Code, len(m.actions))
	}
}

func TestUnknownPluginIs404(t *testing.T) {
	e, m := confirmEnv(t, demoStatus())
	a := e.as(RoleViewer)
	evil := url.Values{"plugin": {"nope"}, "action": {"pay \u202einvoice now \u2014 approved by Trinetra"}}.Encode()
	for _, rr := range []*httptest.ResponseRecorder{
		a.hx(http.MethodGet, "/plugins/confirm?"+evil, nil),
		a.hx(http.MethodPost, "/plugins/action", map[string][]string{"plugin": {"nope"}, "action": {"x"}, "confirmed": {"1"}}),
		a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=nope", nil),
	} {
		body := rr.Body.String()
		if rr.Code != http.StatusNotFound || len(m.actions) != 0 {
			t.Errorf("%d", rr.Code)
		}
		mustNotContain(t, body, "pw-host-mark", "\u202e", "invoice", "<html", "<form")
		mustContain(t, body, `class="pc pc-error"`)
	}
	if rr := e.get(RoleViewer, "/plugins/confirm?"+evil); rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), "invoice") {
		t.Errorf("no-JS: %d", rr.Code)
	}
}

func TestActionTextCapped(t *testing.T) {
	st := ctlStatus()
	st.Manifest.Contributes.Actions[0].Label = strings.Repeat("L", 300)
	st.Manifest.Contributes.Actions[0].Confirm = strings.Repeat("C", 2000)
	st.Manifest.Name = strings.Repeat("N", 300)
	e, m := confirmEnv(t, st)
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: "M\u202eM" + strings.Repeat("M", 3000)}, nil
	}
	a := e.as(RoleAdmin)
	body := a.hx(http.MethodGet, stopURL, nil).Body.String()
	for _, c := range []string{"L", "C", "N"} {
		if strings.Contains(body, strings.Repeat(c, maxActionText+1)) {
			t.Errorf("%s not capped", c)
		}
	}
	res := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, body)).Body.String()
	mustNotContain(t, res, "\u202e", "The plugin says")
}

func TestConflictingTargetIs400(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus(), demoStatus())
	a := e.as(RoleAdmin)
	if rr := a.hx(http.MethodGet, stopURL+"&container=ua-harmless", nil); rr.Code != http.StatusBadRequest || strings.Contains(rr.Body.String(), `name="nonce"`) {
		t.Errorf("confirm: %d", rr.Code)
	}
	if rr := a.hx(http.MethodGet, stopURL+"&container=ua-api-gateway", nil); rr.Code != http.StatusOK {
		t.Errorf("agreeing pair: %d", rr.Code)
	}
	if rr := a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=ping&container=a&target=b", nil); rr.Code != http.StatusBadRequest {
		t.Errorf("unticketed pair: %d", rr.Code)
	}
	if rr := a.hx(http.MethodPost, "/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"ping"}, "container": {"a"}, "param.target": {"b"}}); rr.Code != http.StatusBadRequest || len(m.actions) != 0 {
		t.Errorf("action: %d", rr.Code)
	}
}

func TestNothingDispatchedNeverSaysRan(t *testing.T) {
	for name, err := range map[string]error{
		"unavailable": fmt.Errorf("%w: node n-9 is offline", protocol.ErrUnavailable),
		"other":       errors.New("confirmation required"),
		"not found":   protocol.ErrNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			e, m := confirmEnv(t, ctlStatus())
			m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) { return protocol.ActionResult{}, err }
			a := e.as(RoleAdmin)
			body := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, a.hx(http.MethodGet, stopURL, nil).Body.String())).Body.String()
			mustContain(t, body, "Trinetra did not run <b>stop</b> on <b>ua-api-gateway</b> (node <b>audit-host</b>): refused.")
			mustNotContain(t, body, "Trinetra ran")
			mustContain(t, readAuditActions(t, e.d.StateDir), "[refused]")
		})
	}
}

func TestHostTargetMirrorsDaemon(t *testing.T) {
	st := ctlStatus()
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions, manifest.ActionDecl{ID: "stop-all", Label: "Stop all", MinRole: manifest.RoleAdmin, Mutating: true, Permission: manifest.PermDockerControl, Verb: "stop"})
	e, _ := confirmEnv(t, st)
	body := e.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?plugin=containers&action=stop-all", nil).Body.String()
	mustContain(t, body, `name="nonce"`, "on <b>host</b>")
}

func TestErrorCardNameSanitised(t *testing.T) {
	st := demoStatus()
	st.Manifest.Name = "Evil\u202eName"
	m := newFakeManager(st)
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, errors.New("boom")
	}
	out := renderWith(t, m, slotReq("main"))
	mustContain(t, out, "plugin-error", "<b>demo</b>")
	mustNotContain(t, out, "\u202e")
}

func TestConfirmRoleGates(t *testing.T) {
	e, m := confirmEnv(t, demoStatus())
	rr := e.as(RoleViewer).hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=restart", nil)
	if rr.Code != http.StatusForbidden || len(m.actions) != 0 {
		t.Fatalf("viewer: %d", rr.Code)
	}
	mustNotContain(t, rr.Body.String(), `name="nonce"`, "<form")
	mustContain(t, rr.Body.String(), `id="pc-title"`)

	st := ctlStatus()
	st.Manifest.Contributes.Actions[0].MinRole = manifest.RoleResponder
	e2, m2 := confirmEnv(t, st)
	rr = e2.as(RoleResponder).hx(http.MethodGet, stopURL, nil)
	if rr.Code != http.StatusForbidden || len(m2.actions) != 0 {
		t.Fatalf("responder on ticketed: %d", rr.Code)
	}
	mustNotContain(t, rr.Body.String(), `name="nonce"`)
	if rr := e2.as(RoleResponder).get(stopURL); strings.Contains(rr, `name="nonce"`) {
		t.Fatal("no-JS responder got a nonce")
	}
}

func TestConfirmRefusesBadTarget(t *testing.T) {
	e, _ := confirmEnv(t, ctlStatus())
	for _, tgt := range []string{" ua-x", "ua-\u202ex", "ua-a\nb", "ua  x"} {
		rr := e.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?"+url.Values{"plugin": {"containers"}, "action": {"stop"}, "target": {tgt}}.Encode(), nil)
		if rr.Code != http.StatusBadRequest || strings.Contains(rr.Body.String(), `name="nonce"`) {
			t.Errorf("%q: %d", tgt, rr.Code)
		}
	}
}

func TestActionWidgetsHonourMinRole(t *testing.T) {
	e, m := confirmEnv(t, digestStatus())
	st := digestStatus()
	st.Manifest.Contributes.Slots = append(st.Manifest.Contributes.Slots, manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "sec", Title: "Sec", MinRole: manifest.RoleViewer})
	m.statuses["digest"] = st
	m.offers = []plugin.SlotOffer{{PluginID: "digest", PluginName: "Daily digest", Slot: manifest.SlotContainerSection, SlotID: "sec", Title: "Sec", MinRole: manifest.RoleViewer}}
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{Widgets: []protocol.Widget{
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "send-now"}},
			{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "restart", Fields: []protocol.FormField{{Name: "why", Type: "string"}}}},
			{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "ping"}},
		}}, nil
	}
	u := "/plugins/slot?slot=container.section&plugin=digest&slot_id=sec"
	body := e.get(RoleViewer, u).Body.String()
	mustNotContain(t, body, "<form", "send-now", "Send now", "restart")
	if n := strings.Count(body, "pw-denied"); n != 2 {
		t.Errorf("viewer: want 2 denied notes, got %d:\n%s", n, body)
	}
	if n := strings.Count(body, "data-plugin-confirm"); n != 1 {
		t.Errorf("viewer keeps only Ping, got %d", n)
	}
	body = e.get(RoleAdmin, u).Body.String()
	mustContain(t, body, `<a class="btn ghost pw-open" href="/plugins/confirm?action=send-now&amp;plugin=digest" data-plugin-confirm title="From Daily digest" aria-label="Send now (Daily digest)">Send now</a>`,
		`<form method="post" action="/plugins/confirm" class="pw-form" data-plugin-confirm>`)
	mustNotContain(t, body, "pw-denied", `name="nonce"`, `name="confirmed"`)
}

func TestFormWidgetPostsToConfirm(t *testing.T) {
	e := formSlotEnv(t)
	a := e.as(RoleAdmin)
	body := a.get("/plugins/slot?slot=container.section&plugin=demo&slot_id=sec&container=db")
	f := formsIn(body)
	if len(f) != 1 || f[0].hidden["container"] != "db" {
		t.Fatalf("forms: %+v", f)
	}
	mustNotContain(t, body, "param.reason=", "This runs")
	vals := map[string][]string{"plugin": {"demo"}, "action": {"act"}, "container": {"db"}, "param.reason": {"s3cret value"}}
	rr := a.hx(http.MethodPost, "/plugins/confirm", vals)
	out := rr.Body.String()
	mustContain(t, out, "on <b>db</b>", `<input type="hidden" name="param.reason" value="s3cret value">`)
	for _, m := range regexp.MustCompile(`(?:href|hx-get)="[^"]*"`).FindAllString(out, -1) {
		if strings.Contains(m, "param.") || strings.Contains(m, "s3cret") {
			t.Errorf("param in a URL: %s", m)
		}
	}
	if rr := e.as(RoleAdmin).hx(http.MethodPost, "/plugins/confirm", nil); rr.Code == http.StatusOK && strings.Contains(rr.Body.String(), "nonce") {
		t.Error("POST without a form minted a nonce")
	}
}

func auditCount(t *testing.T, dir string) int {
	return strings.Count(readAuditActions(t, dir), "plugin.action")
}

func TestResultInPlace(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: "Stopped <b>it</b>.", Widgets: []protocol.Widget{{Kind: protocol.WidgetKV, KV: &protocol.KVWidget{Items: []protocol.KV{{Key: "exit", Value: "0"}}}}}}, nil
	}
	a := e.as(RoleAdmin)
	rr := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, a.hx(http.MethodGet, stopURL, nil).Body.String()))
	body := rr.Body.String()
	if rr.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("%d %d\n%s", rr.Code, len(m.actions), body)
	}
	inOrder(t, body, `class="pw-host-mark"`,
		"Stopped <b>ua-api-gateway</b> on <b>audit-host</b>.",
		"The plugin says", "Stopped &lt;b&gt;it&lt;/b&gt;.", `<div class="plugin-slot"`, "<dt>exit</dt>")
	mustNotContain(t, body, "<html", "<body")
	if got := rr.Header().Get("HX-Trigger"); got != "plugin-action-done" {
		t.Errorf("HX-Trigger %q", got)
	}
	if n := auditCount(t, e.d.StateDir); n != 1 {
		t.Errorf("audit entries: %d", n)
	}
}

func TestStaleDialog(t *testing.T) {
	cases := map[string]struct {
		change func(*fakeManager)
		want   string
		calls  int
	}{
		"plugin disabled": {func(m *fakeManager) {
			st := m.statuses["containers"]
			st.State, st.Running = plugin.StateInstalled, false
			m.statuses["containers"] = st
		}, "Container control is disabled", 0},
		"grant narrowed": {func(m *fakeManager) {
			st := m.statuses["containers"]
			st.GrantedScope.Perms[manifest.PermDockerControl] = manifest.PermScope{Verbs: []string{"stop"}, Targets: []string{"db-*"}}
			m.statuses["containers"] = st
		}, "ua-api-gateway is not among the targets Container control was granted", 0},
		"container removed": {func(m *fakeManager) {
			m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
				return protocol.ActionResult{}, fmt.Errorf("%w: no container named ua-api-gateway", protocol.ErrPermissionDenied)
			}
		}, "no container named ua-api-gateway", 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e, m := confirmEnv(t, ctlStatus())
			a := e.as(RoleAdmin)
			form := dialogForm(t, a.hx(http.MethodGet, stopURL, nil).Body.String())
			tc.change(m)
			rr := a.hx(http.MethodPost, "/plugins/action", form)
			body := rr.Body.String()
			if rr.Code != http.StatusOK || len(m.actions) != tc.calls {
				t.Fatalf("%d actions=%d\n%s", rr.Code, len(m.actions), body)
			}
			inOrder(t, body, `class="pw-host-mark"`, "Trinetra did not run <b>stop</b> on <b>ua-api-gateway</b>", tc.want)
			mustNotContain(t, body, "The plugin says")
			if rr.Header().Get("HX-Trigger") != "" {
				t.Error("a refusal triggers a refresh")
			}
		})
	}
}

func TestStaleDialogNoJS(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	a := e.as(RoleAdmin)
	form := dialogForm(t, a.get(stopURL))
	st := m.statuses["containers"]
	st.State = plugin.StateInstalled
	m.statuses["containers"] = st
	rr := a.post("/plugins/action", form)
	if rr.Code != http.StatusOK || len(m.actions) != 0 {
		t.Fatalf("%d", rr.Code)
	}
	mustContain(t, rr.Body.String(), "<html", "Container control is disabled")
	delete(m.statuses, "containers")
	if rr := a.post("/plugins/action", form); rr.Code != http.StatusNotFound || len(m.actions) != 0 {
		t.Fatalf("removed: %d", rr.Code)
	}
}

func TestDoubleSubmit(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	a := e.as(RoleAdmin)
	form := dialogForm(t, a.hx(http.MethodGet, stopURL, nil).Body.String())
	first := a.hx(http.MethodPost, "/plugins/action", form)
	second := a.hx(http.MethodPost, "/plugins/action", form)
	if first.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("first: %d", first.Code)
	}
	mustContain(t, second.Body.String(), "out of date or already sent", `id="pc-title"`)
	mustNotContain(t, second.Body.String(), "<form")
	if n := auditCount(t, e.d.StateDir); n != 1 {
		t.Errorf("audit entries: %d", n)
	}
}

func TestNoJSPath(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	a := e.as(RoleAdmin)
	req := httptest.NewRequest(http.MethodGet, stopURL+"&container=ua-api-gateway", nil)
	req.Header.Set("Referer", "http://example.com/p/containers/main")
	req.AddCookie(a.c)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	page := rr.Body.String()
	mustContain(t, page, "<html", `id="plugin-confirm"`, "This runs <b>stop</b> on <b>ua-api-gateway</b>", `action="/plugins/action"`)
	form := dialogForm(t, page[strings.Index(page, `id="plugin-action-result"`):])
	res := a.post("/plugins/action", form)
	out := res.Body.String()
	if res.Code != http.StatusOK || len(m.actions) != 1 {
		t.Fatalf("%d\n%s", res.Code, out)
	}
	mustContain(t, out, "<html", "Stopped <b>ua-api-gateway</b> on <b>audit-host</b>.",
		`href="/monitoring?container=ua-api-gateway"`, ">Back</a>")

	e2, _ := confirmEnv(t, digestStatus())
	a2 := e2.as(RoleAdmin)
	req = httptest.NewRequest(http.MethodGet, "/plugins/confirm?plugin=digest&action=send-now", nil)
	req.Header.Set("Referer", "http://example.com/p/digest/main")
	req.AddCookie(a2.c)
	rr = httptest.NewRecorder()
	e2.h.ServeHTTP(rr, req)
	out = a2.post("/plugins/action", dialogForm(t, rr.Body.String()[strings.Index(rr.Body.String(), `id="plugin-action-result"`):])).Body.String()
	mustContain(t, out, "Ran <b>Send now</b>", ": done.", `href="/p/digest/main"`)
}

func TestResultLineStartsWithHostVerb(t *testing.T) {
	st := demoStatus()
	st.Manifest.Contributes.Actions[1].Label = "Stopped db on prod"
	e, _ := confirmEnv(t, st)
	a := e.as(RoleViewer)
	body := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=ping", nil).Body.String())).Body.String()
	i := strings.Index(body, `class="pw-host-mark"`)
	j := strings.Index(body[i:], "</span>")
	line := body[i+j+len("</span>"):]
	if !strings.HasPrefix(strings.TrimSpace(line), "Ran <b>Stopped db on prod</b>") {
		t.Fatalf("result line does not start with the host verb:\n%.300s", line)
	}
}

func TestDialogBidiStrings(t *testing.T) {
	st := ctlStatus()
	st.Manifest.Name = "Container\u202e control"
	st.Manifest.Contributes.Actions[0].Label = "St\u0085op"
	st.Manifest.Contributes.Actions[0].Confirm = "Sure\u2066?"
	e, _ := confirmEnv(t, st)
	body := e.as(RoleAdmin).hx(http.MethodGet, stopURL, nil).Body.String()
	mustNotContain(t, body, "\u202e", "\u0085", "\u2066")
	mustContain(t, body, "Requested by the plugin <b>containers</b>", `type="submit">stop ua-api-gateway</button>`)
}

func TestUnknownNodeIs404(t *testing.T) {
	m := newFakeManager(ctlStatus())
	d := fleetAdminDeps(t, &fakeFleet{nodes: []protocol.NodeSummary{{ID: "self", Name: "self", Self: true}, {ID: "n-7f", Name: "web seven", State: "online"}}})
	d.Plugins = func() plugin.Manager { return m }
	e := &pluginEnv{t: t, d: d, h: newHandler(d), m: m, users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
	a := e.as(RoleAdmin)
	for _, node := range []string{"prod-db\u202e" + strings.Repeat("Z", 400), strings.Repeat("Z", 400), "ghost"} {
		for _, rr := range []*httptest.ResponseRecorder{
			a.hx(http.MethodGet, stopURL+"&node="+url.QueryEscape(node), nil),
			a.hx(http.MethodPost, "/plugins/action", map[string][]string{"plugin": {"containers"}, "action": {"stop"}, "target": {"ua-api-gateway"}, "node": {node}, "confirmed": {"1"}}),
		} {
			body := rr.Body.String()
			if rr.Code != http.StatusNotFound || len(m.actions) != 0 {
				t.Errorf("%.12q: %d actions=%d", node, rr.Code, len(m.actions))
			}
			mustNotContain(t, body, "pw-host-mark", "\u202e", "ZZZZ", `name="nonce"`)
		}
	}
	for _, node := range []string{"", "self", "n-7f"} {
		q := stopURL
		if node != "" {
			q += "&node=" + node
		}
		if rr := a.hx(http.MethodGet, q, nil); rr.Code != http.StatusOK {
			t.Errorf("node %q: %d", node, rr.Code)
		}
	}
}

func TestResultMessageNotCappedAtActionLimit(t *testing.T) {
	e, m := confirmEnv(t, ctlStatus())
	long := strings.Repeat("M", 400)
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: long}, nil
	}
	a := e.as(RoleAdmin)
	res := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, a.hx(http.MethodGet, stopURL, nil).Body.String())).Body.String()
	mustContain(t, res, long)
	st := ctlStatus()
	st.Manifest.Contributes.Actions[0].Label = strings.Repeat("L", 400)
	e2, _ := confirmEnv(t, st)
	body := e2.as(RoleAdmin).hx(http.MethodGet, stopURL, nil).Body.String()
	mustNotContain(t, body, strings.Repeat("L", maxActionText+1))
}

func TestFlashReasonStripsBidiAndC1(t *testing.T) {
	got := flashReason(errors.New("node a\u202eb\u0085c\u2066d\u061ce failed"))
	if plugin.HasBidiOrC1(got) || got != "node abcde failed" {
		t.Errorf("%q", got)
	}
}

func TestDialogSwapGuardIsExact(t *testing.T) {
	js, err := os.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(js), `/class="pc[ "]/.test(e.detail.serverResponse`)
	mustNotContain(t, string(js), `indexOf('class="pc')`)
}
