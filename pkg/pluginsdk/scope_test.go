package pluginsdk_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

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

func TestFakeHostTicketFlow(t *testing.T) {
	h := pluginsdktest.New(t, "tk", []plugin.Permission{plugin.PermNotifySend}, nil)
	m := plugin.Manifest{Contributes: plugin.Contributes{Actions: []plugin.ActionDecl{
		{ID: "restart", Label: "Restart", MinRole: plugin.RoleAdmin, Permission: plugin.PermDockerControl, Mutating: true, Verb: "restart"},
		{ID: "look", Label: "Look", MinRole: plugin.RoleViewer},
	}}}
	h.SetManifest(m)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("tk")})
	var seen []string
	p.HandleAction("restart", func(_ context.Context, req plugin.ActionRequest) (plugin.ActionResult, error) {
		seen = append(seen, req.Ticket)
		err := pluginsdk.HostCall(p, plugin.MethodNotify, map[string]string{"title": "t", "body": "b", "severity": "info", "ticket": req.Ticket}, nil)
		return plugin.ActionResult{OK: err == nil}, err
	})
	p.HandleAction("look", func(_ context.Context, req plugin.ActionRequest) (plugin.ActionResult, error) {
		seen = append(seen, req.Ticket)
		return plugin.ActionResult{OK: true}, nil
	})
	h.Start(p)
	if _, err := h.Invoke(plugin.ActionRequest{Action: "look"}); err != nil || seen[0] != "" {
		t.Fatalf("%v %q", err, seen)
	}
	if _, err := h.Invoke(plugin.ActionRequest{Action: "restart"}); err != nil || seen[1] != pluginsdktest.FakeTicket {
		t.Fatalf("%v %q", err, seen)
	}
	if got := h.Tickets(); !reflect.DeepEqual(got, []string{pluginsdktest.FakeTicket}) {
		t.Fatalf("%v", got)
	}
	err := pluginsdk.HostCall(p, plugin.MethodNotify, map[string]string{"title": "t", "body": "b", "severity": "info", "ticket": pluginsdktest.FakeTicket}, nil)
	if !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("spent ticket accepted: %v", err)
	}
	if got := h.Tickets(); len(got) != 2 {
		t.Fatalf("%v", got)
	}
}
