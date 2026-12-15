package pluginsdk_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestContainerActionRoundTrip(t *testing.T) {
	h, p := ticketHost(t, dockerCtl, grantAll)
	h.SetContainerAction(func(r protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error) {
		return protocol.ContainerActionResponse{Job: "j-" + r.Verb}, nil
	})
	res, err := h.Invoke(restartReq("restart", "web"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.ContainerAction(protocol.ContainerActionRequest{Name: "web", Verb: "restart", TimeoutS: 30, Ticket: res.Message})
	if err != nil || out.Job != "j-restart" {
		t.Fatalf("%+v %v", out, err)
	}
	got := h.ContainerActions()
	if len(got) != 1 || got[0] != (protocol.ContainerActionRequest{Name: "web", Verb: "restart", TimeoutS: 30, Ticket: res.Message}) {
		t.Fatalf("%+v", got)
	}
}

func TestFakeContainerActionRechecks(t *testing.T) {
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"restart", "stop"}, Targets: []string{"web-*", "db", "label"}},
	}}
	h, p := ticketHost(t, dockerCtl, scope)
	h.SetContainers([]protocol.ContainerView{{Name: "lab", Labels: map[string]string{"trinetra.control": "true"}}, {Name: "plain"}})
	called := 0
	h.SetContainerAction(func(protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error) {
		called++
		return protocol.ContainerActionResponse{}, nil
	})
	if err := brokerCall(p, "", "restart", "web-1"); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("no ticket: %v", err)
	}
	for _, c := range [][2]string{{"stop", "web-1"}, {"restart", "db"}} {
		res, err := h.Invoke(restartReq("restart", "web-1"))
		if err != nil {
			t.Fatal(err)
		}
		if err := brokerCall(p, res.Message, c[0], c[1]); !errors.Is(err, pluginsdk.ErrTicket) {
			t.Fatalf("%v: %v", c, err)
		}
	}
	res, _ := h.Invoke(restartReq("restart", "web-1"))
	if err := brokerCall(p, res.Message, "kill", "web-1"); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("verb: %v", err)
	}
	for _, target := range []string{"cache", "plain"} {
		res, err := h.Invoke(restartReq("restart", target))
		if err != nil {
			t.Fatal(err)
		}
		if err := brokerCall(p, res.Message, "restart", target); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a container this plugin may control") {
			t.Fatalf("%s: %v", target, err)
		}
	}
	if called != 0 || len(h.ContainerActions()) != 0 {
		t.Fatalf("handler ran %d times: %+v", called, h.ContainerActions())
	}
	res, _ = h.Invoke(restartReq("restart", "lab"))
	if err := brokerCall(p, res.Message, "restart", "lab"); err != nil || called != 1 {
		t.Fatalf("labelled: %v %d", err, called)
	}
	u, up := ticketHost(t, dockerCtl, manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"all"}, Unattended: true}}})
	if err := brokerCall(up, "", "restart", "web-1"); err != nil || len(u.ContainerActions()) != 1 {
		t.Fatalf("unattended: %v", err)
	}
	n, np := ticketHost(t, []manifest.Permission{manifest.PermNotifySend}, scope)
	if err := brokerCall(np, "", "restart", "web-1"); err == nil || len(n.ContainerActions()) != 0 {
		t.Fatalf("ungranted: %v", err)
	}
}

func TestFakeContainerActionChecksShape(t *testing.T) {
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"restart", "stop", "start", "rm"}, Targets: []string{"all"}, Unattended: true}}}
	h, p := ticketHost(t, dockerCtl, scope)
	for _, r := range []protocol.ContainerActionRequest{
		{Name: "web", Verb: "rm"},
		{Name: "web", Verb: ""},
		{Name: "web", Verb: "stop", TimeoutS: protocol.MaxStopTimeoutS + 1},
		{Name: "web", Verb: "stop", TimeoutS: -1},
		{Name: "web", Verb: "start", TimeoutS: 5},
		{Name: "-f", Verb: "start"},
		{Name: "/web", Verb: "start"},
		{Name: "", Verb: "start"},
		{Name: "a b", Verb: "start"},
	} {
		if _, err := p.ContainerAction(r); !errors.Is(err, pluginsdk.ErrPermissionDenied) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	if got := h.ContainerActions(); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if _, err := p.ContainerAction(protocol.ContainerActionRequest{Name: "web", Verb: "stop", TimeoutS: protocol.MaxStopTimeoutS}); err != nil {
		t.Fatal(err)
	}
}
