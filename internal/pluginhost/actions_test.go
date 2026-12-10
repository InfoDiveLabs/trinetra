package pluginhost

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type actEnv struct {
	t      *testing.T
	a      *Actions
	now    time.Time
	scope  map[string]manifest.Scope
	deny   []string
	own    Own
	mu     sync.Mutex
	lines  []plugin.AuditEntry
	auditE error
	events []string
	evPay  []any
}

func newActEnv(t *testing.T) *actEnv {
	e := &actEnv{t: t, now: time.Unix(1_700_000_000, 0), scope: map[string]manifest.Scope{}}
	e.scope["p"] = dockerScope(false, "all")
	e.a = NewActions(ActionDeps{
		Scope: func(id string) (manifest.Scope, bool) { s, ok := e.scope[id]; return s, ok },
		Deny:  func() []string { return e.deny },
		Own:   func() Own { return e.own },
		Audit: func(l plugin.AuditEntry) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.auditE != nil {
				return e.auditE
			}
			e.lines = append(e.lines, l)
			return nil
		},
		Emit: func(kind string, perm manifest.Permission, payload any) {
			e.events = append(e.events, kind+"/"+string(perm))
			e.evPay = append(e.evPay, payload)
		},
		Now: func() time.Time { return e.now },
	})
	return e
}

func dockerScope(unattended bool, targets ...string) manifest.Scope {
	return manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"start", "restart", "kill"}, Unattended: unattended, Targets: targets},
	}}
}

func (e *actEnv) call(target string) Call {
	return Call{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: target, ID: cid(target), HostnamePath: hostnameOf(cid(target)), HostsPath: dirOf(cid(target)) + "hosts",
		ResolvConfPath: dirOf(cid(target)) + "resolv.conf", NetworkMode: "bridge", Kind: KindContainer}
}

func (e *actEnv) mint(c Call) string {
	e.t.Helper()
	tk, err := e.a.Mint(Ticket{Plugin: c.Plugin, Perm: c.Perm, Verb: c.Verb, Target: c.Target, User: "alice", Via: "web"})
	if err != nil {
		e.t.Fatal(err)
	}
	return tk
}

func (e *actEnv) ticketed(target string) Call {
	c := e.call(target)
	c.Ticket = e.mint(c)
	return c
}

func (e *actEnv) begin(c Call) *Run {
	e.t.Helper()
	r, err := e.a.Begin(c)
	if err != nil {
		e.t.Fatalf("Begin: %v", err)
	}
	return r
}

func TestTicketIsSingleUse(t *testing.T) {
	e := newActEnv(t)
	c := e.ticketed("web")
	e.begin(c).End(nil)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("second use: %v", err)
	}
}

func TestTicketExpiresAfter10s(t *testing.T) {
	e := newActEnv(t)
	c := e.ticketed("web")
	e.now = e.now.Add(10 * time.Second)
	e.begin(c).End(nil)
	c = e.ticketed("web")
	e.now = e.now.Add(10*time.Second + time.Millisecond)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("late: %v", err)
	}
}

func TestTicketBoundToPluginPermVerbTarget(t *testing.T) {
	e := newActEnv(t)
	e.scope["q"] = e.scope["p"]
	e.scope["p"].Perms[manifest.PermDockerPrune] = manifest.PermScope{Verbs: []string{"restart"}}
	for name, mut := range map[string]func(*Call){
		"plugin": func(c *Call) { c.Plugin = "q" },
		"perm":   func(c *Call) { c.Perm = manifest.PermDockerPrune },
		"verb":   func(c *Call) { c.Verb = "kill" },
		"target": func(c *Call) { c.Target = "db" },
	} {
		c := e.ticketed("web")
		mut(&c)
		if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrTicket) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	c := e.ticketed("web")
	bad := c
	bad.Verb = "kill"
	_, _ = e.a.Begin(bad)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("ticket survived a mismatch: %v", err)
	}
}

func TestMintIs128BitsHex(t *testing.T) {
	e := newActEnv(t)
	seen := map[string]bool{}
	for i := range 1000 {
		tk := e.mint(e.call(fmt.Sprint("c", i)))
		if len(tk) != 32 || strings.Trim(tk, "0123456789abcdef") != "" || seen[tk] {
			t.Fatalf("bad ticket %q", tk)
		}
		seen[tk] = true
		e.now = e.now.Add(protocol.TicketTTL + time.Second)
	}
}

func TestMintCapPerPlugin(t *testing.T) {
	e := newActEnv(t)
	for range protocol.MaxLiveTickets {
		e.mint(e.call("web"))
	}
	if _, err := e.a.Mint(Ticket{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web", User: "a"}); err == nil {
		t.Fatal("65th mint accepted")
	}
	e.scope["o"] = e.scope["p"]
	if _, err := e.a.Mint(Ticket{Plugin: "o", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web", User: "a"}); err != nil {
		t.Fatalf("other plugin: %v", err)
	}
	e.now = e.now.Add(protocol.TicketTTL + time.Millisecond)
	e.mint(e.call("web"))
}

func TestNoTicketNeedsUnattended(t *testing.T) {
	e := newActEnv(t)
	_, err := e.a.Begin(e.call("web"))
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "docker.control needs an admin's click; this plugin was not granted unattended use") {
		t.Fatalf("got %v", err)
	}
	e.scope["p"] = dockerScope(true, "all")
	r := e.begin(e.call("web"))
	if r.User != "unattended" {
		t.Fatalf("user %q", r.User)
	}
}

func TestUnattendedCapPerTarget(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = dockerScope(true, "all")
	for range protocol.UnattendedPerTargetHour {
		e.begin(e.call("web")).End(nil)
		e.now = e.now.Add(time.Minute)
	}
	if _, err := e.a.Begin(e.call("web")); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("7th: %v", err)
	}
	e.begin(e.call("db")).End(nil)
	e.begin(e.ticketed("web")).End(nil)
}

func TestVerbOutsideGrantRefused(t *testing.T) {
	e := newActEnv(t)
	c := e.call("web")
	c.Verb = "pause"
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("got %v", err)
	}
}

func TestTargetOutsideGrantRefused(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = dockerScope(false, "web*")
	if _, err := e.a.Begin(e.ticketed("db")); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "db is not among the containers this plugin was granted") {
		t.Fatalf("got %v", err)
	}
	e.begin(e.ticketed("web-1")).End(nil)
}

func TestEmptyTargetsMatchNothing(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = dockerScope(false)
	if _, err := e.a.Begin(e.ticketed("web")); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("got %v", err)
	}
}

func TestGrantIsReadFromRecordNotManifest(t *testing.T) {
	e := newActEnv(t)
	s := dockerScope(false, "all")
	s.Perms[manifest.PermDockerControl] = manifest.PermScope{Verbs: []string{"start"}, Targets: []string{"all"}}
	e.scope["p"] = s
	if _, err := e.a.Begin(e.ticketed("web")); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("restart allowed by a start-only grant: %v", err)
	}
}

func TestNarrowedTargetsApplyToNextCall(t *testing.T) {
	e := newActEnv(t)
	e.begin(e.ticketed("db")).End(nil)
	e.scope["p"] = dockerScope(false, "web")
	if _, err := e.a.Begin(e.ticketed("db")); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("narrowed grant not applied: %v", err)
	}
	e.begin(e.ticketed("web")).End(nil)
	delete(e.scope, "p")
	if _, err := e.a.Begin(e.ticketed("web")); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("unknown plugin: %v", err)
	}
}

func TestProtectedBuiltins(t *testing.T) {
	e := newActEnv(t)
	e.own = Own{ContainerID: cid("trinetra")}
	e.scope["p"] = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermSystemdControl: {Verbs: []string{"restart"}, Targets: []string{"all"}},
		manifest.PermProcSignal:     {Verbs: []string{"TERM"}, Targets: []string{"all"}},
		manifest.PermDockerControl:  {Verbs: []string{"restart"}, Targets: []string{"all"}},
	}}
	unit := func(n string) Call {
		return Call{Plugin: "p", Perm: manifest.PermSystemdControl, Verb: "restart", Target: n, Kind: KindUnit}
	}
	for n, rule := range map[string]string{"sshd.service": "ssh*", "systemd-journald.service": "systemd-*", "trinetra.service": "trinetra*",
		"user@1000.service": "user@*", "dbus.service": "dbus*", "getty@tty1.service": "getty@*", "NetworkManager.service": "NetworkManager*"} {
		c := unit(n)
		c.Ticket = e.mint(c)
		if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "protected") || !strings.Contains(err.Error(), rule) {
			t.Fatalf("%s: %v", n, err)
		}
	}
	for n, rule := range map[string]string{"sshd": "sshd", "init": "init", "trinetra-web": "trinetra*"} {
		c := Call{Plugin: "p", Perm: manifest.PermProcSignal, Verb: "TERM", Target: n, Kind: KindProcess}
		c.Ticket = e.mint(c)
		if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), rule) {
			t.Fatalf("process %s: %v", n, err)
		}
	}
	var c Call
	c = e.call("trinetra")
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("own container: %v", err)
	}
	c = unit("nginx.service")
	c.Ticket = e.mint(c)
	e.begin(c).End(nil)
}

func TestProtectedReasonNamesRule(t *testing.T) {
	r, ok := Protected(KindUnit, "sshd.service", ContainerFacts{}, Own{}, nil)
	if ok || !strings.Contains(r, "ssh*") {
		t.Fatalf("%q %v", r, ok)
	}
	if _, ok := Protected(KindUnit, "nginx.service", ContainerFacts{}, Own{}, nil); !ok {
		t.Fatal("nginx refused")
	}
	if r, ok := Protected(KindHost, "host", ContainerFacts{}, Own{}, []string{"host"}); ok || r == "" {
		t.Fatal("deny list not applied to host kind")
	}
}

func TestControlDenyWins(t *testing.T) {
	e := newActEnv(t)
	e.deny = []string{"db*"}
	if _, err := e.a.Begin(e.ticketed("db-1")); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("db-1: %v", err)
	}
	e.begin(e.ticketed("web")).End(nil)
	e.deny = nil
	e.begin(e.ticketed("db-1")).End(nil)
	e.deny = []string{"web"}
	if _, err := e.a.Begin(e.ticketed("web")); err == nil {
		t.Fatal("exact deny ignored")
	}
}

func TestDenyMatchesMatchName(t *testing.T) {
	e := newActEnv(t)
	e.deny = []string{"proj"}
	c := e.call("shown")
	c.Match = "proj"
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); err == nil {
		t.Fatal("deny on Match ignored")
	}
}

func TestOwnUnknownRefusesAllContainers(t *testing.T) {
	e := newActEnv(t)
	e.own = Own{Unknown: true}
	_, err := e.a.Begin(e.ticketed("web"))
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "cannot identify") {
		t.Fatalf("got %v", err)
	}
}

func TestRatePerPlugin(t *testing.T) {
	e := newActEnv(t)
	e.scope["q"] = e.scope["p"]
	for range protocol.ActionsPerMinute {
		e.begin(e.ticketed("web")).End(nil)
	}
	if _, err := e.a.Begin(e.ticketed("web")); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("31st: %v", err)
	}
	c := e.call("web")
	c.Plugin = "q"
	c.Ticket = e.mint(c)
	e.begin(c).End(nil)
	e.now = e.now.Add(time.Minute + time.Second)
	e.begin(e.ticketed("web")).End(nil)
}

func TestInflightCaps(t *testing.T) {
	e := newActEnv(t)
	r1 := e.begin(e.ticketed("a"))
	e.begin(e.ticketed("b"))
	if _, err := e.a.Begin(e.ticketed("c")); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("third: %v", err)
	}
	r1.End(nil)
	e.begin(e.ticketed("c"))
}

func TestSecondCallOnBusyTargetRefused(t *testing.T) {
	e := newActEnv(t)
	e.scope["q"] = e.scope["p"]
	r := e.begin(e.ticketed("web-1"))
	for _, plug := range []string{"p", "q"} {
		c := e.call("web-1")
		c.Plugin = plug
		c.Ticket = e.mint(c)
		if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "already running on web-1") {
			t.Fatalf("%s: %v", plug, err)
		}
	}
	r.End(nil)
	e.begin(e.ticketed("web-1")).End(nil)
}

func TestAuditBeforeRun(t *testing.T) {
	e := newActEnv(t)
	e.auditE = errors.New("disk full")
	_, err := e.a.Begin(e.ticketed("web"))
	if err == nil || !strings.Contains(err.Error(), "the action was not run: the audit log could not be written: disk full") {
		t.Fatalf("got %v", err)
	}
	e.auditE = nil
	e.begin(e.ticketed("a"))
	e.begin(e.ticketed("b"))
}

func TestAuditLinesAllowedThenResult(t *testing.T) {
	e := newActEnv(t)
	r := e.begin(e.ticketed("web"))
	e.now = e.now.Add(250 * time.Millisecond)
	r.End(nil)
	r = e.begin(e.ticketed("db"))
	r.End(errors.New("boom"))
	if len(e.lines) != 4 {
		t.Fatalf("%d lines: %+v", len(e.lines), e.lines)
	}
	l := e.lines[0]
	if l.Action != "plugin.action" || l.Actor != "alice" || l.Via != "web" || l.Plugin != "p" || l.Detail != "docker.control restart web: allowed" {
		t.Fatalf("%+v", l)
	}
	if d := e.lines[1].Detail; !strings.Contains(d, ": ok") || !strings.Contains(d, "250ms") {
		t.Fatalf("%q", d)
	}
	if d := e.lines[3].Detail; !strings.Contains(d, "failed: boom") {
		t.Fatalf("%q", d)
	}
	e.scope["p"] = dockerScope(true, "all")
	e.begin(e.call("x")).End(nil)
	if l := e.lines[4]; l.Actor != "unattended" || l.Via != "plugin" {
		t.Fatalf("%+v", l)
	}
}

func TestRefusedAuditIsCapped(t *testing.T) {
	e := newActEnv(t)
	for range 100 {
		_, _ = e.a.Begin(e.call("web"))
	}
	if len(e.lines) != protocol.RefusedAuditPerMinute+1 || !strings.Contains(e.lines[60].Detail, "further refusals are suppressed") {
		t.Fatalf("%d lines", len(e.lines))
	}
	e.now = e.now.Add(time.Minute + time.Second)
	_, _ = e.a.Begin(e.call("web"))
	if len(e.lines) != 63 || !strings.Contains(e.lines[61].Detail, "suppressed 40") {
		t.Fatalf("%d lines, %+v", len(e.lines), e.lines[61:])
	}
}

func TestForgetFlushesSuppressedCount(t *testing.T) {
	e := newActEnv(t)
	for range 70 {
		_, _ = e.a.Begin(e.call("web"))
	}
	n := len(e.lines)
	e.a.Forget("p")
	if len(e.lines) != n+1 || !strings.Contains(e.lines[n].Detail, "suppressed 10") {
		t.Fatalf("%+v", e.lines[n:])
	}
}

func TestEndEmitsEventOnSuccessOnly(t *testing.T) {
	e := newActEnv(t)
	c := e.ticketed("web")
	c.Event = "container.action"
	e.begin(c).End(nil)
	if len(e.events) != 1 || e.events[0] != "container.action/docker.read" {
		t.Fatalf("%v", e.events)
	}
	p := e.evPay[0].(map[string]string)
	if p["plugin"] != "p" || p["verb"] != "restart" || p["target"] != "web" || p["user"] != "alice" {
		t.Fatalf("%v", p)
	}
	c = e.ticketed("web")
	c.Event = "container.action"
	e.begin(c).End(errors.New("x"))
	if len(e.events) != 1 {
		t.Fatalf("failed run emitted: %v", e.events)
	}
}

func TestForgetDropsTickets(t *testing.T) {
	e := newActEnv(t)
	c := e.ticketed("web")
	e.a.Forget("p")
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("got %v", err)
	}
}

func TestReadPermOf(t *testing.T) {
	for p, want := range map[manifest.Permission]manifest.Permission{
		manifest.PermDockerPrune: manifest.PermDockerRead, manifest.PermSystemdControl: manifest.PermSystemdRead,
		manifest.PermGuestsControl: manifest.PermGuestsRead, manifest.PermHostPower: "",
	} {
		if got := readPermOf(p); got != want {
			t.Fatalf("%s: %q", p, got)
		}
	}
}

func TestUnattendedMapStaysBounded(t *testing.T) {
	e := newActEnv(t)
	for i := range 50 {
		_, _ = e.a.Begin(e.call(fmt.Sprint("t", i)))
	}
	e.scope["p"] = dockerScope(true, "web")
	for i := range 50 {
		_, _ = e.a.Begin(e.call(fmt.Sprint("t", i)))
	}
	if n := len(e.a.unattended); n != 0 {
		t.Fatalf("%d keys after refusals", n)
	}
	e.scope["p"] = dockerScope(true, "all")
	e.begin(e.call("a")).End(nil)
	e.now = e.now.Add(2 * time.Hour)
	e.begin(e.call("b")).End(nil)
	if n := len(e.a.unattended); n != 1 {
		t.Fatalf("%d keys, stale key kept", n)
	}
}

func TestOversizedAndOddFieldsRefused(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = dockerScope(true, "all")
	for name, tc := range map[string]struct {
		mut  func(*Call)
		want string
	}{
		"long target": {func(c *Call) { c.Target = strings.Repeat("a", 201) }, "characters a name cannot have"},
		"odd target":  {func(c *Call) { c.Target = "web\n; rm" }, "characters a name cannot have"},
		"odd verb":    {func(c *Call) { c.Verb = "re start" }, "characters a name cannot have"},
		"no kind":     {func(c *Call) { c.Kind = "" }, "known target kind"},
		"bad kind":    {func(c *Call) { c.Kind = "nope" }, "known target kind"},
	} {
		c := e.call("web")
		tc.mut(&c)
		if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	e.begin(e.call("web-1")).End(nil)
	_, _ = e.a.Begin(e.call(strings.Repeat("a\n", 300)))
	for _, l := range e.lines {
		if len(l.Detail) > 400 {
			t.Fatalf("audit line not bounded: %d bytes", len(l.Detail))
		}
	}
}

func TestEscapedUnitNameIsCallable(t *testing.T) {
	e := newActEnv(t)
	name := `foo\x2dbar.service`
	e.scope["p"] = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermSystemdControl: {Verbs: []string{"restart"}, Targets: []string{name}}}}
	c := Call{Plugin: "p", Perm: manifest.PermSystemdControl, Verb: "restart", Target: name, Kind: KindUnit}
	c.Ticket = e.mint(c)
	e.begin(c).End(nil)
	c.Kind, c.Ticket = KindContainer, ""
	if _, err := e.a.Begin(c); err == nil {
		t.Fatal("backslash accepted outside the unit kind")
	}
}

func TestEmptyViaIsPlugin(t *testing.T) {
	e := newActEnv(t)
	c := e.call("web")
	tk, _ := e.a.Mint(Ticket{Plugin: "p", Perm: c.Perm, Verb: c.Verb, Target: c.Target, User: "alice"})
	c.Ticket = tk
	e.begin(c).End(nil)
	if e.lines[0].Via != "plugin" {
		t.Fatalf("via %q", e.lines[0].Via)
	}
}

func TestVerbRefusalBurnsTicket(t *testing.T) {
	e := newActEnv(t)
	c := e.call("web")
	c.Verb = "pause"
	c.Ticket = e.mint(c)
	_, _ = e.a.Begin(c)
	if e.a.tickets[c.Ticket].at != (time.Time{}) {
		t.Fatal("ticket survived a grant refusal")
	}
}

func TestMintNeedsUser(t *testing.T) {
	e := newActEnv(t)
	if _, err := e.a.Mint(Ticket{Plugin: "p", Perm: manifest.PermDockerControl, Verb: "restart", Target: "web"}); err == nil {
		t.Fatal("empty user accepted")
	}
}

func TestDenyChecksTargetAndMatch(t *testing.T) {
	e := newActEnv(t)
	e.deny = []string{"shown"}
	c := e.call("shown")
	c.Match = "other"
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); err == nil {
		t.Fatal("deny on Target ignored when Match is set")
	}
}

func TestSecondEndIsNoOp(t *testing.T) {
	e := newActEnv(t)
	r := e.begin(e.ticketed("web"))
	r.End(nil)
	n := len(e.lines)
	other := e.begin(e.ticketed("web"))
	r.End(nil)
	if len(e.lines) != n+1 || e.a.inflight["p"] != 1 {
		t.Fatalf("second End acted: lines %d inflight %d", len(e.lines), e.a.inflight["p"])
	}
	other.End(nil)
}

func TestConcurrentSameTicketOneWins(t *testing.T) {
	e := newActEnv(t)
	c := e.ticketed("web")
	var wins, n = 0, 20
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := e.a.Begin(c); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
				r.End(nil)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
}

func TestInteractiveOnlyPermissionNeverRunsWithoutTicket(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermHostPower: {Verbs: []string{"reboot"}, Unattended: true},
	}}
	_, err := e.a.Begin(Call{Plugin: "p", Perm: manifest.PermHostPower, Verb: "reboot", Target: "host", Kind: KindHost})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("got %v", err)
	}
}

func cid(name string) string {
	s := sha256.Sum256([]byte(name))
	return hex.EncodeToString(s[:])
}

func dirOf(id string) string { return "/var/lib/docker/containers/" + id + "/" }

func hostnameOf(id string) string { return dirOf(id) + "hostname" }

func factsOf(id string) ContainerFacts {
	return ContainerFacts{ID: id, HostnamePath: hostnameOf(id), HostsPath: dirOf(id) + "hosts", ResolvConfPath: dirOf(id) + "resolv.conf", NetworkMode: "bridge"}
}

func TestProtectedNetworkPeer(t *testing.T) {
	peer, self, other := cid("peer"), cid("self"), cid("other")
	own := Own{ContainerID: peer}
	const shares = "this container shares Trinetra's network or is Trinetra's own container"
	const nofiles = "Docker reports no hostname, hosts or resolv.conf file for this container; cannot rule out that it shares Trinetra's network"
	joined := func(f ContainerFacts) ContainerFacts {
		f.HostnamePath, f.HostsPath, f.ResolvConfPath, f.NetworkMode = hostnameOf(peer), dirOf(peer)+"hosts", dirOf(peer)+"resolv.conf", "container:"+peer
		return f
	}
	for _, c := range []struct {
		name string
		f    ContainerFacts
		own  Own
		want string
	}{
		{"peer", factsOf(peer), own, shares},
		{"self", joined(factsOf(self)), own, shares},
		{"self under another data root", func() ContainerFacts {
			f := factsOf(self)
			f.HostnamePath = "/srv/docker/containers/" + peer + "/hostname"
			return f
		}(), own, shares},
		{"self with /etc/hostname bind-mounted", func() ContainerFacts { f := joined(factsOf(self)); f.HostnamePath = "/etc/hostname"; return f }(), own, shares},
		{"self, only the network mode names the anchor", func() ContainerFacts { f := factsOf(self); f.NetworkMode = "container:" + peer; return f }(), own, shares},
		{"self, only resolv.conf under the anchor", func() ContainerFacts { f := factsOf(self); f.ResolvConfPath = dirOf(peer) + "resolv.conf"; return f }(), own, shares},
		{"self, only hosts under the anchor", func() ContainerFacts { f := factsOf(self); f.HostsPath = dirOf(peer) + "hosts"; return f }(), own, shares},
		{"no files", ContainerFacts{ID: other, NetworkMode: "bridge"}, own, nofiles},
		{"short id", func() ContainerFacts { f := factsOf(other); f.ID = other[:12]; return f }(), own, "64"},
		{"empty id", func() ContainerFacts { f := factsOf(other); f.ID = ""; return f }(), own, "64"},
		{"uppercase id", func() ContainerFacts { f := factsOf(other); f.ID = strings.ToUpper(other); return f }(), own, "64"},
		{"short id on a bare host", func() ContainerFacts { f := factsOf(other); f.ID = other[:12]; return f }(), Own{}, "64"},
		{"unrelated", factsOf(other), own, ""},
		{"unrelated joined to another", func() ContainerFacts { f := factsOf(other); f.NetworkMode = "container:" + self; return f }(), own, ""},
		{"near miss", func() ContainerFacts { f := factsOf(other); f.HostnamePath = dirOf(peer+"x") + "hostname"; return f }(), own, ""},
		{"only hostname reported", ContainerFacts{ID: other, HostnamePath: hostnameOf(other)}, own, ""},
		{"bare host, no files", ContainerFacts{ID: other}, Own{}, ""},
	} {
		r, ok := Protected(KindContainer, "web", c.f, c.own, nil)
		if c.want == "" {
			if !ok {
				t.Errorf("%s: refused: %s", c.name, r)
			}
			continue
		}
		if ok || !strings.Contains(r, c.want) {
			t.Errorf("%s: got %q %v, want refusal with %q", c.name, r, ok, c.want)
		}
	}
}

func TestBeginPassesHostnamePath(t *testing.T) {
	e := newActEnv(t)
	e.own = Own{ContainerID: cid("peer")}
	c := e.call("web")
	c.HostnamePath = hostnameOf(cid("peer"))
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "shares Trinetra's network") {
		t.Fatalf("got %v", err)
	}
	c = e.call("web")
	c.HostnamePath, c.NetworkMode = "/etc/hostname", "container:"+cid("peer")
	c.Ticket = e.mint(c)
	if _, err := e.a.Begin(c); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "shares Trinetra's network") {
		t.Fatalf("network mode: %v", err)
	}
	e.begin(e.ticketed("web")).End(nil)
}

func TestRunDoEndsOnce(t *testing.T) {
	e := newActEnv(t)
	r := e.begin(e.ticketed("web"))
	n := len(e.lines)
	if err := r.Do(func() error { return errors.New("nope") }); err == nil || err.Error() != "nope" {
		t.Fatalf("%v", err)
	}
	r.End(nil)
	if len(e.lines) != n+1 || !strings.HasSuffix(e.lines[n].Detail, "restart web: failed: nope (0ms)") || e.a.inflight["p"] != 0 {
		t.Fatalf("%+v inflight %d", e.lines[n:], e.a.inflight["p"])
	}
}

func TestRunDoPanicEndsAndRepanics(t *testing.T) {
	e := newActEnv(t)
	r := e.begin(e.ticketed("web"))
	n := len(e.lines)
	func() {
		defer func() {
			if v := recover(); v != "boom" {
				t.Fatalf("recovered %v", v)
			}
		}()
		_ = r.Do(func() error { panic("boom") })
	}()
	if len(e.lines) != n+1 || !strings.Contains(e.lines[n].Detail, "failed: panicked") || len(e.events) != 0 || e.a.busy["container\x00web"] {
		t.Fatalf("%+v %v", e.lines[n:], e.events)
	}
}
