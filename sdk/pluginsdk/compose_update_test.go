package pluginsdk_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func updateHost(t *testing.T, sc manifest.PermScope) (*pluginsdktest.FakeHost, *pluginsdk.Plugin) {
	t.Helper()
	h := pluginsdktest.New(t, "up", []manifest.Permission{manifest.PermDockerUpdate}, nil)
	h.SetScope(manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerUpdate: sc}})
	h.SetManifest(manifest.Manifest{Contributes: manifest.Contributes{Actions: []manifest.ActionDecl{
		{ID: "update", Label: "Update", MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerUpdate, Mutating: true, Verb: "update"}}}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("up")})
	p.HandleAction("update", func(_ context.Context, req protocol.ActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: req.Ticket}, nil
	})
	h.Start(p)
	return h, p
}

func updateTicket(t *testing.T, h *pluginsdktest.FakeHost, project string) string {
	t.Helper()
	res, err := h.Invoke(protocol.ActionRequest{Action: "update", Confirmed: true, Params: map[string]string{"target": project}})
	if err != nil || res.Message == "" {
		t.Fatalf("%+v %v", res, err)
	}
	return res.Message
}

func TestComposeUpdateRoundTrip(t *testing.T) {
	h, p := updateHost(t, manifest.PermScope{Verbs: []string{"update"}, Targets: []string{"shop"}})
	var got []protocol.ComposeUpdateRequest
	h.SetComposeUpdate(func(r protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error) {
		got = append(got, r)
		return protocol.ComposeUpdateResponse{Job: "j-" + r.Project}, nil
	})
	tk := updateTicket(t, h, "shop")
	out, err := p.ComposeUpdate("shop", tk)
	if err != nil || out.Job != "j-shop" || len(got) != 1 || got[0] != (protocol.ComposeUpdateRequest{Project: "shop", Ticket: tk}) {
		t.Fatalf("%+v %v %+v", out, err, got)
	}
}

func TestFakeComposeUpdateRechecks(t *testing.T) {
	h, p := updateHost(t, manifest.PermScope{Verbs: []string{"update"}, Targets: []string{"shop", "blog"}})
	called := 0
	h.SetComposeUpdate(func(protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error) {
		called++
		return protocol.ComposeUpdateResponse{Job: "j"}, nil
	})
	if _, err := p.ComposeUpdate("blog", updateTicket(t, h, "shop")); !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("shop ticket spent on blog: %v", err)
	}
	if _, err := p.ComposeUpdate("shop", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("no ticket: %v", err)
	}
	for _, name := range []string{"../x", "-f", "A", "", strings.Repeat("a", 65)} {
		if _, err := p.ComposeUpdate(name, ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a Compose project this plugin may update") {
			t.Errorf("%q: %v", name, err)
		}
	}
	if called != 0 {
		t.Fatalf("handler ran %d times", called)
	}
	if _, err := p.ComposeUpdate("shop", updateTicket(t, h, "shop")); err != nil || called != 1 {
		t.Fatalf("%v %d", err, called)
	}

	u, up := updateHost(t, manifest.PermScope{Verbs: []string{"update"}, Targets: []string{"shop"}, Unattended: true})
	ucalled := 0
	u.SetComposeUpdate(func(protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error) {
		ucalled++
		return protocol.ComposeUpdateResponse{}, nil
	})
	if _, err := up.ComposeUpdate("blog", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a Compose project this plugin may update") {
		t.Fatalf("project outside the grant: %v", err)
	}
	if _, err := up.ComposeUpdate("shop", ""); err != nil || ucalled != 1 {
		t.Fatalf("unattended: %v %d", err, ucalled)
	}
}
