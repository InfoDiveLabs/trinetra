package pluginhost

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type tkRig struct {
	u    *UI
	e    *actEnv
	fp   *fakePlugin
	got  chan protocol.ActionRequest
	node string
}

func newTkRig(t *testing.T) *tkRig {
	inv := newFakeInv()
	fp := startFakePlugin(t, inv, "p")
	perms := []manifest.Permission{manifest.PermMetricsRead, manifest.PermDockerControl, manifest.PermHostPower}
	p := enabledPlugin("p", perms...)
	p.Manifest.Contributes.Actions = []manifest.ActionDecl{
		{ID: "restart", Label: "Restart", MinRole: manifest.RoleResponder, Permission: manifest.PermDockerControl, Mutating: true, Verb: "restart"},
		{ID: "reboot", Label: "Reboot", MinRole: manifest.RoleAdmin, Permission: manifest.PermHostPower, Mutating: true, Verb: "reboot"},
		{ID: "read", Label: "Read", MinRole: manifest.RoleViewer, Permission: manifest.PermMetricsRead},
		{ID: "noverb", Label: "NoVerb", MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true},
	}
	inv.add(p)
	e := newActEnv(t)
	e.scope["p"] = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web-1", "db"}},
		manifest.PermHostPower:     {Verbs: []string{"reboot"}},
	}}
	reg := NewRegistrar(control.NewTokens())
	_, _ = reg.Register("p", perms, false)
	r := &tkRig{e: e, fp: fp, got: make(chan protocol.ActionRequest, 8), node: "alpha"}
	fp.handler = func(req protocol.Request) (any, string) {
		var ar protocol.ActionRequest
		_ = json.Unmarshal(req.Params, &ar)
		r.got <- ar
		return protocol.ActionResult{OK: true}, ""
	}
	r.u = NewUI(func() plugin.Inventory { return inv }, NewCaller(func() plugin.Inventory { return inv }), reg, e.a, func() string { return r.node })
	return r
}

func (r *tkRig) req(action string, role manifest.Role) protocol.UIActionRequest {
	q := protocol.UIActionRequest{PluginID: "p", Request: protocol.ActionRequest{
		Action: action, Confirmed: true, User: protocol.UserContext{Name: "alice", Role: role},
		Context: protocol.SlotContext{Container: "web-1"},
	}}
	switch action {
	case "restart":
		q.Permission, q.Verb, q.Target = manifest.PermDockerControl, "restart", "web-1"
	case "reboot":
		q.Permission, q.Verb, q.Target = manifest.PermHostPower, "reboot", "host"
	case "noverb":
		q.Permission, q.Target = manifest.PermDockerControl, "web-1"
	}
	return q
}

func (r *tkRig) mustGet(t *testing.T) protocol.ActionRequest {
	t.Helper()
	select {
	case ar := <-r.got:
		return ar
	default:
		t.Fatal("plugin was not called")
		return protocol.ActionRequest{}
	}
}

func TestTicketedActionNeedsAdmin(t *testing.T) {
	r := newTkRig(t)
	if _, err := r.u.InvokeAction(r.req("restart", manifest.RoleResponder)); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("responder: %v", err)
	}
	if _, err := r.u.InvokeAction(r.req("restart", manifest.RoleViewer)); err == nil {
		t.Fatal("viewer allowed")
	}
	if r.fp.calls.Load() != 0 {
		t.Fatal("plugin called")
	}
}

func TestTicketedActionMintsTicket(t *testing.T) {
	r := newTkRig(t)
	if _, err := r.u.InvokeAction(r.req("restart", manifest.RoleAdmin)); err != nil {
		t.Fatal(err)
	}
	ar := r.mustGet(t)
	if len(ar.Ticket) != 32 {
		t.Fatalf("ticket %q", ar.Ticket)
	}
	run, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web-1", ID: cid("web-1"), Kind: KindContainer, Ticket: ar.Ticket})
	if err != nil {
		t.Fatal(err)
	}
	if run.User != "alice" {
		t.Fatalf("user %q", run.User)
	}
	run.End(nil)
}

func TestTicketFromCallerIsOverwritten(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.Ticket = "x"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
	if tk := r.mustGet(t).Ticket; tk == "x" || len(tk) != 32 {
		t.Fatalf("ticket %q", tk)
	}
	q = r.req("read", manifest.RoleAdmin)
	q.Request.Ticket = "x"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
	if tk := r.mustGet(t).Ticket; tk != "" {
		t.Fatalf("non-ticketed kept %q", tk)
	}
}

func TestTargetResolutionOrder(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.Params = map[string]string{"target": "db"}
	run := func(want string) {
		t.Helper()
		if _, err := r.u.InvokeAction(q); err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		ar := r.mustGet(t)
		b, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: want, ID: cid(want), Kind: KindContainer, Ticket: ar.Ticket})
		if err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		b.End(nil)
	}
	run("web-1")
	q.Request.Context.Container = ""
	q.Target = "db"
	run("db")
	q.Request.Params = nil
	q = r.req("reboot", manifest.RoleAdmin)
	q.Request.Context.Container = ""
	q.Reauth, q.TypedHost = r.e.now.Unix(), "alpha"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
	ar := r.mustGet(t)
	b, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermHostPower, Verb: "reboot", Target: "host", Kind: KindHost, Ticket: ar.Ticket})
	if err != nil {
		t.Fatal(err)
	}
	b.End(nil)
}

func TestTargetShapeRefused(t *testing.T) {
	r := newTkRig(t)
	for _, tg := range []string{strings.Repeat("a", 201), "web\x01", "wéb", "web\n1"} {
		q := r.req("restart", manifest.RoleAdmin)
		q.Request.Context.Container = tg
		if _, err := r.u.InvokeAction(q); err == nil {
			t.Errorf("%q accepted", tg)
		}
	}
	if r.fp.calls.Load() != 0 || len(r.e.a.tickets) != 0 {
		t.Fatal("call or mint happened")
	}
}

func TestTicketedActionChecksGrant(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.Context.Container, q.Target = "other", "other"
	if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("target outside grant: %v", err)
	}
	if _, err := r.u.InvokeAction(r.req("noverb", manifest.RoleAdmin)); err == nil {
		t.Fatal("verbless ticketed action allowed")
	}
	r.e.scope["p"] = manifest.Scope{}
	if _, err := r.u.InvokeAction(r.req("restart", manifest.RoleAdmin)); err == nil {
		t.Fatal("ungranted")
	}
	if r.fp.calls.Load() != 0 || len(r.e.a.tickets) != 0 {
		t.Fatal("call or mint happened")
	}
}

func TestNonTicketedActionGetsNoTicket(t *testing.T) {
	r := newTkRig(t)
	if _, err := r.u.InvokeAction(r.req("read", manifest.RoleViewer)); err != nil {
		t.Fatal(err)
	}
	if tk := r.mustGet(t).Ticket; tk != "" || len(r.e.a.tickets) != 0 {
		t.Fatalf("ticket %q", tk)
	}
}

func TestCriticalNeedsReauthAndTypedHost(t *testing.T) {
	r := newTkRig(t)
	now := r.e.now.Unix()
	cases := []struct {
		name   string
		reauth int64
		typed  string
		ok     bool
		msg    string
	}{
		{"missing", 0, "alpha", false, "this action needs a fresh passkey confirmation"},
		{"stale", now - 121, "alpha", false, "this action needs a fresh passkey confirmation"},
		{"future", now + 10, "alpha", false, "this action needs a fresh passkey confirmation"},
		{"wrong host", now, "beta", false, `type the host name "alpha" to confirm`},
		{"no host", now, "", false, `type the host name "alpha" to confirm`},
		{"fresh", now - 119, "alpha", true, ""},
		{"slight skew", now + 3, "alpha", true, ""},
	}
	for _, c := range cases {
		q := r.req("reboot", manifest.RoleAdmin)
		q.Reauth, q.TypedHost = c.reauth, c.typed
		_, err := r.u.InvokeAction(q)
		if c.ok {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			ar := r.mustGet(t)
			b, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermHostPower, Verb: "reboot", Target: "host", Kind: KindHost, Ticket: ar.Ticket})
			if err != nil {
				t.Errorf("%s: spend: %v", c.name, err)
			} else {
				b.End(nil)
			}
			continue
		}
		want := protocol.ErrReauthRequired
		if strings.HasPrefix(c.msg, "type") {
			want = protocol.ErrTypedHost
		}
		if err == nil || !strings.Contains(err.Error(), c.msg) || !errors.Is(err, want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if r.fp.calls.Load() != 2 || len(r.e.a.tickets) != 0 {
		t.Fatalf("calls %d tickets %d", r.fp.calls.Load(), len(r.e.a.tickets))
	}
}

func TestUnconfirmedTicketedActionRefused(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.Confirmed = false
	if _, err := r.u.InvokeAction(q); err == nil || err.Error() != "confirmation required" {
		t.Fatalf("%v", err)
	}
	if r.fp.calls.Load() != 0 || len(r.e.a.tickets) != 0 {
		t.Fatal("call or mint happened")
	}
}

func TestViaIsRecordedOnTicket(t *testing.T) {
	r := newTkRig(t)
	for _, via := range []string{"", "fleet"} {
		q := r.req("restart", manifest.RoleAdmin)
		q.Via = via
		if _, err := r.u.InvokeAction(q); err != nil {
			t.Fatal(err)
		}
		ar := r.mustGet(t)
		b, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web-1", ID: cid("web-1"), Kind: KindContainer, Ticket: ar.Ticket})
		if err != nil {
			t.Fatal(err)
		}
		b.End(nil)
		want := via
		if want == "" {
			want = "web"
		}
		if l := r.e.lines[len(r.e.lines)-1]; l.Via != want || l.Actor != "alice" {
			t.Fatalf("via %q: %+v", via, l)
		}
	}
}

func TestRelayedCriticalCarriesReauth(t *testing.T) {
	r := newTkRig(t)
	q := r.req("reboot", manifest.RoleAdmin)
	q.Via, q.TypedHost = "fleet", "alpha"
	q.Reauth = r.e.now.Unix() - 121
	if _, err := r.u.InvokeAction(q); err == nil || !strings.Contains(err.Error(), "fresh passkey") {
		t.Fatalf("stale: %v", err)
	}
	q.Reauth = r.e.now.Unix()
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
}

func TestTypedHostFollowsLiveServerName(t *testing.T) {
	r := newTkRig(t)
	r.node = "my-server"
	q := r.req("reboot", manifest.RoleAdmin)
	q.Reauth, q.TypedHost = r.e.now.Unix(), "os-hostname"
	if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrTypedHost) {
		t.Fatalf("os hostname: %v", err)
	}
	q.TypedHost = "my-server"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
	r.node = ""
	q.TypedHost = ""
	if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrTypedHost) {
		t.Fatalf("empty name: %v", err)
	}
}

func TestEmptyUserNameRefused(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.User.Name = ""
	if _, err := r.u.InvokeAction(q); err == nil {
		t.Fatal("anonymous admin minted")
	}
	if r.fp.calls.Load() != 0 || len(r.e.a.tickets) != 0 {
		t.Fatal("call or mint happened")
	}
}

func TestHostPermissionTargetIsHost(t *testing.T) {
	r := newTkRig(t)
	q := r.req("reboot", manifest.RoleAdmin)
	q.Reauth, q.TypedHost = r.e.now.Unix(), "alpha"
	q.Request.Context.Container = "web-1"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
	ar := r.mustGet(t)
	if _, err := r.e.a.Begin(Call{Plugin: "p", Perm: manifest.PermHostPower, Verb: "reboot", Target: "host", Kind: KindHost, Ticket: ar.Ticket}); err != nil {
		t.Fatal(err)
	}
}

func TestRelayedActionMustMatchWhatWasShown(t *testing.T) {
	cases := map[string]func(q *protocol.UIActionRequest){
		"verb":       func(q *protocol.UIActionRequest) { q.Verb = "kill" },
		"permission": func(q *protocol.UIActionRequest) { q.Permission = manifest.PermHostPower },
		"target":     func(q *protocol.UIActionRequest) { q.Target = "db" },
		"empty":      func(q *protocol.UIActionRequest) { q.Permission, q.Verb, q.Target = "", "", "" },
		"no target":  func(q *protocol.UIActionRequest) { q.Target = "" },
		"no verb":    func(q *protocol.UIActionRequest) { q.Verb = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := newTkRig(t)
			q := r.req("restart", manifest.RoleAdmin)
			mutate(&q)
			if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrActionMismatch) {
				t.Fatalf("got %v", err)
			}
			if r.fp.calls.Load() != 0 {
				t.Fatal("plugin called")
			}
		})
	}
	r := newTkRig(t)
	if _, err := r.u.InvokeAction(r.req("restart", manifest.RoleAdmin)); err != nil {
		t.Fatal(err)
	}
}

func TestActionMismatchIsAWireSentinel(t *testing.T) {
	if !errors.Is(protocol.WireError(protocol.ErrActionMismatch.Error()), protocol.ErrActionMismatch) {
		t.Fatal("not rebuilt")
	}
}

func TestRefusedRelayedMintIsAudited(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Verb = "kill"
	q.Via = "fleet"
	if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrActionMismatch) {
		t.Fatalf("%v", err)
	}
	r.e.mu.Lock()
	n := len(r.e.lines)
	var last plugin.AuditEntry
	if n > 0 {
		last = r.e.lines[n-1]
	}
	r.e.mu.Unlock()
	if n != 1 || last.Via != "fleet" || last.Actor != "alice" || !strings.Contains(last.Detail, "refused") {
		t.Fatalf("lines %d: %+v", n, last)
	}
	for range 3 * protocol.RefusedAuditPerMinute {
		_, _ = r.u.InvokeAction(q)
	}
	r.e.mu.Lock()
	n = len(r.e.lines)
	r.e.mu.Unlock()
	if n > protocol.RefusedAuditPerMinute+1 {
		t.Fatalf("refusals not capped: %d lines", n)
	}
	q.Via = ""
	before := n
	_, _ = r.u.InvokeAction(q)
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	if len(r.e.lines) != before {
		t.Fatal("a web refusal was audited by the node")
	}
}

func TestMintRefusesLongOrUnprintableUserName(t *testing.T) {
	for _, name := range []string{strings.Repeat("a", 65), "al\nice", "ali\x00ce", "ali\u202ece", "\xff\xfe"} {
		r := newTkRig(t)
		q := r.req("restart", manifest.RoleAdmin)
		q.Request.User.Name = name
		if _, err := r.u.InvokeAction(q); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%q: %v", name, err)
		}
		if r.fp.calls.Load() != 0 {
			t.Errorf("%q: plugin called", name)
		}
	}
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.User.Name = strings.Repeat("a", 64)
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
}

func TestMintAcceptsNonASCIIUserName(t *testing.T) {
	r := newTkRig(t)
	q := r.req("restart", manifest.RoleAdmin)
	q.Request.User.Name = "सूरज"
	if _, err := r.u.InvokeAction(q); err != nil {
		t.Fatal(err)
	}
}
