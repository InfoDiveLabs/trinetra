package pluginsdk_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func TestScopeFromHello(t *testing.T) {
	h := pluginsdktest.New(t, "sc", []plugin.Permission{plugin.PermDockerControl}, nil)
	want := plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{
		plugin.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web"}},
	}}
	h.SetScope(want)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("sc")})
	h.Start(p)
	got := p.Scope()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	var ps pluginsdk.PermScope = got.Perms[plugin.PermDockerControl]
	if !ps.AllowsVerb("restart") {
		t.Fatal("verb lost")
	}
}

func ticketHost(t *testing.T, granted []plugin.Permission, scope plugin.Scope) (*pluginsdktest.FakeHost, *pluginsdk.Plugin) {
	t.Helper()
	h := pluginsdktest.New(t, "tk", granted, nil)
	h.SetScope(scope)
	h.SetManifest(plugin.Manifest{Contributes: plugin.Contributes{Actions: []plugin.ActionDecl{
		{ID: "restart", Label: "Restart", MinRole: plugin.RoleAdmin, Permission: plugin.PermDockerControl, Mutating: true, Verb: "restart"},
		{ID: "stop", Label: "Stop", MinRole: plugin.RoleAdmin, Permission: plugin.PermDockerControl, Mutating: true, Verb: "stop"},
		{ID: "reboot", Label: "Reboot", MinRole: plugin.RoleAdmin, Permission: plugin.PermHostPower, Mutating: true, Verb: "reboot"},
		{ID: "look", Label: "Look", MinRole: plugin.RoleViewer},
		{ID: "peek", Label: "Peek", MinRole: plugin.RoleResponder, Permission: plugin.PermDockerRead},
	}}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("tk")})
	for _, id := range []string{"restart", "stop", "reboot", "look", "peek"} {
		p.HandleAction(id, func(_ context.Context, req plugin.ActionRequest) (plugin.ActionResult, error) {
			return plugin.ActionResult{OK: true, Message: req.Ticket}, nil
		})
	}
	h.Start(p)
	return h, p
}

func brokerCall(p *pluginsdk.Plugin, ticket, verb, target string) error {
	return pluginsdk.HostCall(p, plugin.MethodNotify, map[string]string{"title": "t", "body": "b", "severity": "info",
		"ticket": ticket, "permission": "docker.control", "verb": verb, "target": target}, nil)
}

var grantAll = plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{
	plugin.PermDockerControl: {Verbs: []string{"restart", "stop"}, Targets: []string{"web", "db"}},
	plugin.PermHostPower:     {Verbs: []string{"reboot"}},
}}

var dockerCtl = []plugin.Permission{plugin.PermDockerControl, plugin.PermHostPower, plugin.PermNotifySend}

func restartReq(action, target string) plugin.ActionRequest {
	return plugin.ActionRequest{Action: action, Confirmed: true, Context: plugin.SlotContext{Container: target}}
}

func TestFakeHostTicketFlow(t *testing.T) {
	h, p := ticketHost(t, dockerCtl, grantAll)
	res, err := h.Invoke(plugin.ActionRequest{Action: "look"})
	if err != nil || res.Message != "" {
		t.Fatalf("%v %q", err, res.Message)
	}
	res, err = h.Invoke(restartReq("restart", "web"))
	if err != nil || res.Message != pluginsdktest.FakeTicket {
		t.Fatalf("%v %q", err, res.Message)
	}
	if err := brokerCall(p, res.Message, "restart", "web"); err != nil {
		t.Fatal(err)
	}
	if err := brokerCall(p, res.Message, "restart", "web"); !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("spent ticket accepted: %v", err)
	}
	if got := h.Tickets(); len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestFakeTicketBoundToVerbAndTarget(t *testing.T) {
	h, p := ticketHost(t, dockerCtl, grantAll)
	for _, c := range [][2]string{{"stop", "web"}, {"restart", "db"}} {
		res, err := h.Invoke(restartReq("restart", "web"))
		if err != nil {
			t.Fatal(err)
		}
		err = brokerCall(p, res.Message, c[0], c[1])
		if !errors.Is(err, pluginsdk.ErrTicket) || !strings.Contains(err.Error(), "expired, spent or issued for another action") {
			t.Fatalf("%v %v", c, err)
		}
	}
}

func TestFakeTicketsCoexistAndExpire(t *testing.T) {
	h, p := ticketHost(t, dockerCtl, grantAll)
	now := time.Unix(1000, 0)
	h.SetClock(func() time.Time { return now })
	a, _ := h.Invoke(restartReq("restart", "web"))
	b, _ := h.Invoke(restartReq("restart", "db"))
	if a.Message == b.Message {
		t.Fatal("second Invoke reused the first ticket")
	}
	if err := brokerCall(p, a.Message, "restart", "web"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(plugin.TicketTTL + time.Second)
	if err := brokerCall(p, b.Message, "restart", "db"); !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("expired ticket accepted: %v", err)
	}
}

func TestFakeInvokeAppliesUIGates(t *testing.T) {
	h, _ := ticketHost(t, dockerCtl, grantAll)
	viewer := plugin.UserContext{Name: "v", Role: plugin.RoleViewer}
	if _, err := h.Invoke(plugin.ActionRequest{Action: "restart", Confirmed: true, User: viewer}); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "action restart needs role admin") {
		t.Fatalf("%v", err)
	}
	if _, err := h.Invoke(plugin.ActionRequest{Action: "restart", Context: plugin.SlotContext{Container: "web"}}); err == nil || err.Error() != "confirmation required" {
		t.Fatalf("%v", err)
	}
	resp := plugin.UserContext{Name: "r", Role: plugin.RoleResponder}
	if _, err := h.Invoke(plugin.ActionRequest{Action: "peek", User: resp}); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "action peek needs permission docker.read") {
		t.Fatalf("%v", err)
	}
	r := restartReq("restart", "web")
	r.Ticket = "forged"
	res, err := h.Invoke(r)
	if err != nil || res.Message != pluginsdktest.FakeTicket {
		t.Fatalf("%v %q", err, res.Message)
	}
}

func TestFakeTicketlessNeedsUnattendedGrant(t *testing.T) {
	_, p := ticketHost(t, dockerCtl, plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}}}})
	err := brokerCall(p, "", "restart", "web")
	if !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click; this plugin was not granted unattended use") {
		t.Fatalf("%v", err)
	}
	_, p = ticketHost(t, dockerCtl, plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"restart"}, Unattended: true}}})
	if err := brokerCall(p, "", "restart", "web"); err != nil {
		t.Fatal(err)
	}
}

func TestFakeNonBrokerCallKeepsTicket(t *testing.T) {
	h, p := ticketHost(t, dockerCtl, grantAll)
	res, _ := h.Invoke(restartReq("restart", "web"))
	if err := pluginsdk.HostCall(p, plugin.MethodNotify, map[string]string{"title": "t", "body": "b", "severity": "info", "ticket": res.Message}, nil); err != nil {
		t.Fatal(err)
	}
	if err := brokerCall(p, res.Message, "restart", "web"); err != nil {
		t.Fatalf("ticket burned by a call with no permission: %v", err)
	}
}

func TestFakeInvokeChecksGrantOnMint(t *testing.T) {
	h, _ := ticketHost(t, dockerCtl, plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{
		plugin.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web"}}}})
	if _, err := h.Invoke(restartReq("stop", "web")); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "action stop is outside what tk was granted") {
		t.Fatalf("verb: %v", err)
	}
	if _, err := h.Invoke(restartReq("restart", "db")); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "action restart is outside what tk was granted") {
		t.Fatalf("target: %v", err)
	}
	if _, err := h.Invoke(restartReq("restart", "web")); err != nil {
		t.Fatal(err)
	}
}

func TestFakeCriticalNeedsReauthAndTypedHost(t *testing.T) {
	h, _ := ticketHost(t, dockerCtl, grantAll)
	now := time.Unix(5000, 0)
	h.SetClock(func() time.Time { return now })
	req := plugin.ActionRequest{Action: "reboot", Confirmed: true}
	ui := plugin.UIActionRequest{Request: req, Permission: plugin.PermHostPower, Verb: "reboot", Target: "host", Reauth: now.Unix(), TypedHost: "test-host"}
	stale := ui
	stale.Reauth = now.Add(-plugin.ReauthWindow - time.Second).Unix()
	if _, err := h.InvokeUI(stale); !errors.Is(err, plugin.ErrReauthRequired) {
		t.Fatalf("%v", err)
	}
	if _, err := h.Invoke(req); !errors.Is(err, plugin.ErrReauthRequired) {
		t.Fatalf("%v", err)
	}
	wrong := ui
	wrong.TypedHost = "other"
	if _, err := h.InvokeUI(wrong); !errors.Is(err, plugin.ErrTypedHost) || !strings.Contains(err.Error(), `type the host name "test-host" to confirm`) {
		t.Fatalf("%v", err)
	}
	h.SetNodeName("box")
	if _, err := h.InvokeUI(ui); !errors.Is(err, plugin.ErrTypedHost) {
		t.Fatalf("%v", err)
	}
	ui.TypedHost = "box"
	if _, err := h.InvokeUI(ui); err != nil {
		t.Fatal(err)
	}
}

func TestFakeRelayedActionMustMatchWhatWasShown(t *testing.T) {
	h, _ := ticketHost(t, dockerCtl, grantAll)
	req := plugin.ActionRequest{Action: "restart", Confirmed: true, Context: plugin.SlotContext{Container: "web"}}
	good := plugin.UIActionRequest{Request: req, Permission: plugin.PermDockerControl, Verb: "restart", Target: "web"}
	for name, mut := range map[string]func(*plugin.UIActionRequest){
		"verb":       func(r *plugin.UIActionRequest) { r.Verb = "stop" },
		"permission": func(r *plugin.UIActionRequest) { r.Permission = plugin.PermHostPower },
		"target":     func(r *plugin.UIActionRequest) { r.Target = "db" },
		"empty":      func(r *plugin.UIActionRequest) { r.Permission, r.Verb, r.Target = "", "", "" },
	} {
		q := good
		mut(&q)
		if _, err := h.InvokeUI(q); !errors.Is(err, plugin.ErrActionMismatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := h.InvokeUI(good); err != nil {
		t.Fatal(err)
	}
}

func TestFakeUserNameRule(t *testing.T) {
	for name, ok := range map[string]bool{"सूरज": true, strings.Repeat("a", 64): true, strings.Repeat("a", 65): false, "a\nb": false, "a‮b": false} {
		h, _ := ticketHost(t, dockerCtl, grantAll)
		_, err := h.InvokeUI(plugin.UIActionRequest{Permission: plugin.PermDockerControl, Verb: "restart", Target: "web",
			Request: plugin.ActionRequest{Action: "restart", Confirmed: true, Context: plugin.SlotContext{Container: "web"},
				User: plugin.UserContext{Name: name, Role: plugin.RoleAdmin}}})
		if (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}
