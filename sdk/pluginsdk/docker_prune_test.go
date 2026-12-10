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

var pruneGranted = []manifest.Permission{manifest.PermDockerPrune}

func pruneHost(t *testing.T, sc manifest.PermScope) (*pluginsdktest.FakeHost, *pluginsdk.Plugin) {
	t.Helper()
	h := pluginsdktest.New(t, "pr", pruneGranted, nil)
	h.SetScope(manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: sc}})
	var acts []manifest.ActionDecl
	for _, v := range manifest.InfoOf(manifest.PermDockerPrune).Verbs {
		acts = append(acts, manifest.ActionDecl{ID: v, Label: v, MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerPrune, Mutating: true, Verb: v})
	}
	h.SetManifest(manifest.Manifest{Contributes: manifest.Contributes{Actions: acts}})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("pr")})
	for _, a := range acts {
		p.HandleAction(a.ID, func(_ context.Context, req protocol.ActionRequest) (protocol.ActionResult, error) {
			return protocol.ActionResult{OK: true, Message: req.Ticket}, nil
		})
	}
	h.Start(p)
	return h, p
}

func pruneTicket(t *testing.T, h *pluginsdktest.FakeHost, what string) string {
	t.Helper()
	res, err := h.Invoke(protocol.ActionRequest{Action: what, Confirmed: true})
	if err != nil || res.Message == "" {
		t.Fatalf("%+v %v", res, err)
	}
	return res.Message
}

func TestDockerPruneRoundTrip(t *testing.T) {
	h, p := pruneHost(t, manifest.PermScope{Verbs: []string{"dangling"}})
	var got []protocol.DockerPruneRequest
	h.SetDockerPrune(func(r protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error) {
		got = append(got, r)
		return protocol.DockerPruneResponse{Job: "j-" + r.What}, nil
	})
	tk := pruneTicket(t, h, "dangling")
	out, err := p.DockerPrune("dangling", tk)
	if err != nil || out.Job != "j-dangling" || len(got) != 1 || got[0] != (protocol.DockerPruneRequest{What: "dangling", Ticket: tk}) {
		t.Fatalf("%+v %v %+v", out, err, got)
	}
}

func TestFakePruneRechecks(t *testing.T) {
	h, p := pruneHost(t, manifest.PermScope{Verbs: []string{"dangling", "build-cache", "unused"}})
	called := 0
	h.SetDockerPrune(func(protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error) {
		called++
		return protocol.DockerPruneResponse{Job: "j"}, nil
	})
	if _, err := p.DockerPrune("unused", pruneTicket(t, h, "dangling")); !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("dangling ticket spent on unused: %v", err)
	}
	if _, err := p.DockerPrune("build-cache", pruneTicket(t, h, "dangling")); !errors.Is(err, pluginsdk.ErrTicket) {
		t.Fatalf("dangling ticket spent on build-cache: %v", err)
	}
	if _, err := p.DockerPrune("dangling", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("no ticket: %v", err)
	}
	for _, what := range []string{"volumes", "system", "containers", "-a", ""} {
		if _, err := p.DockerPrune(what, ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "unknown prune") {
			t.Errorf("%q: %v", what, err)
		}
	}
	if called != 0 {
		t.Fatalf("handler ran %d times", called)
	}
	if _, err := p.DockerPrune("dangling", pruneTicket(t, h, "dangling")); err != nil || called != 1 {
		t.Fatalf("%v %d", err, called)
	}

	u, up := pruneHost(t, manifest.PermScope{Verbs: []string{"dangling"}, Unattended: true})
	ucalled := 0
	u.SetDockerPrune(func(protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error) {
		ucalled++
		return protocol.DockerPruneResponse{}, nil
	})
	if _, err := up.DockerPrune("unused", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "outside this plugin's grant") {
		t.Fatalf("verb outside scope: %v", err)
	}
	if _, err := up.DockerPrune("dangling", ""); err != nil || ucalled != 1 {
		t.Fatalf("unattended: %v %d", err, ucalled)
	}
}
