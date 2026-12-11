package web

import (
	"net/http"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	neverStartedReason = "Docker reports no hostname, hosts or resolv.conf file for this container; cannot rule out that it shares Trinetra's network"
	startURL           = "/plugins/confirm?plugin=demo&action=act&container=ua-stopped-db"
)

func TestConfirmShowsRefusal(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	m.refusalFn = func(r plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		if r.Container != "ua-stopped-db" {
			return plugin.ActionRefusalResult{}, nil
		}
		return plugin.ActionRefusalResult{Reason: neverStartedReason, NeverStarted: true}, nil
	}
	a := e.as(RoleAdmin)
	body := a.hx(http.MethodGet, startURL, nil).Body.String()
	inOrder(t, body, "Trinetra cannot start <b>ua-stopped-db</b> from here:",
		"Docker reports no network files for a container that has never run, so Trinetra cannot rule out that it shares its own network.",
		"Start it once with Docker.")
	mustNotContain(t, body, `name="nonce"`, `type="submit"`, `action="/plugins/action"`, "cannot rule out that it shares Trinetra&#39;s network")
	if len(m.refusalReqs) != 1 || m.refusalReqs[0].PluginID != "demo" || m.refusalReqs[0].Action != "act" || m.refusalReqs[0].Container != "ua-stopped-db" {
		t.Fatalf("asked %+v", m.refusalReqs)
	}
	page := a.get(startURL)
	mustContain(t, page, "Trinetra cannot start <b>ua-stopped-db</b> from here:", "Start it once with Docker.")
	mustNotContain(t, page, `name="nonce"`)

	other := a.hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=act&container=web-1", nil).Body.String()
	mustContain(t, other, `name="nonce"`)
	mustNotContain(t, other, "from here")
}

func TestConfirmShowsOtherRefusalWithoutHint(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{Reason: "plugins.control_deny lists db"}, nil
	}
	body := e.as(RoleAdmin).hx(http.MethodGet, "/plugins/confirm?plugin=demo&action=act&container=db", nil).Body.String()
	mustContain(t, body, "Trinetra cannot start <b>db</b> from here: plugins.control_deny lists db.")
	mustNotContain(t, body, "Start it once with Docker", `name="nonce"`, `type="submit"`)
}

func TestRefusalLookupFailureStillConfirms(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{}, protocol.ErrUnavailable
	}
	mustContain(t, e.as(RoleAdmin).hx(http.MethodGet, startURL, nil).Body.String(), `name="nonce"`)
}

func TestRefusedDialogMintsNothingToPost(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{Reason: neverStartedReason, NeverStarted: true}, nil
	}
	a := e.as(RoleAdmin)
	a.hx(http.MethodGet, startURL, nil)
	f := map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"ua-stopped-db"}, "nonce": {""}}
	if rr := a.post("/plugins/action", f); rr.Code != http.StatusConflict || len(m.actions) != 0 {
		t.Fatalf("post after a refused dialog: %d, daemon calls %d", rr.Code, len(m.actions))
	}
}

func TestTargetProtectedAfterOpenExplainsOnRetry(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.hx(http.MethodGet, startURL, nil).Body.String())
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{Reason: neverStartedReason, NeverStarted: true}, nil
	}
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{}, protocol.ErrReauthRequired
	}
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"ua-stopped-db"}, "nonce": {n}})
	body := rr.Body.String()
	mustContain(t, body, "Trinetra cannot start <b>ua-stopped-db</b> from here:", "Start it once with Docker.")
	mustNotContain(t, body, `type="submit"`, `name="nonce"`, `<form`)
}

func TestRefusalLookupMissFallsThrough(t *testing.T) {
	e, m := actionSlotEnv(t, manifest.PermDockerControl, "start")
	m.refusalFn = func(plugin.ActionRefusalRequest) (plugin.ActionRefusalResult, error) {
		return plugin.ActionRefusalResult{}, protocol.ErrNotFound
	}
	mustContain(t, e.as(RoleAdmin).hx(http.MethodGet, startURL, nil).Body.String(), `name="nonce"`)
}
