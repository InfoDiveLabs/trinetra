package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type execCall struct {
	verb     string
	timeoutS int
	id       string
}

type ctlRig struct {
	t        *testing.T
	s        *Service
	inv      *fakeInv
	core     *fakeCore
	mu       sync.Mutex
	own      Own
	deny     []string
	audit    []string
	events   map[string][]protocol.EventNotice
	resolved []string
	execs    []execCall
	labelled map[string]bool
	ids      map[string]string
	canon    map[string]string
	resolveE error
	execFn   func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error)
	verifyFn func(id, name string) error
	verified []string
	facts    func(ContainerFacts) ContainerFacts
	state    string
	logs     func() []errlogtest.Line
	journal  *memJournal
	details  []ContainerDetail
}

var ctlNames = []string{"web-1", "web-2", "db", "lab", "unl"}

func ctlScope(unattended bool, verbs []string, targets ...string) manifest.Scope {
	return manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: verbs, Unattended: unattended, Targets: targets},
	}}
}

var allVerbs = []string{"start", "stop", "restart", "pause", "unpause", "kill"}

func newCtlRig(t *testing.T, scope manifest.Scope) *ctlRig {
	t.Helper()
	r := &ctlRig{t: t, inv: newFakeInv(), events: map[string][]protocol.EventNotice{}, labelled: map[string]bool{"lab": true},
		ids: map[string]string{}, canon: map[string]string{}, journal: &memJournal{}}
	r.core = &fakeCore{}
	for _, n := range ctlNames {
		r.core.mon.Containers = append(r.core.mon.Containers, core.MonitoringContainerView{Name: n, State: "running"})
	}
	now := time.Unix(1_800_000_000, 0)
	r.state = t.TempDir()
	var log errlog.Logger
	log, r.logs = errlogtest.New(t)
	s, err := NewService(ServiceDeps{
		StateDir: r.state, Inventory: func() plugin.Inventory { return r.inv }, Core: r.core, NodeID: "n1", CoreVersion: "v1",
		Now:         func() time.Time { return now },
		Log:         log,
		Errors:      r.journal,
		Own:         func() Own { r.mu.Lock(); defer r.mu.Unlock(); return r.own },
		ControlDeny: func() []string { r.mu.Lock(); defer r.mu.Unlock(); return r.deny },
		Audit: func(e plugin.AuditEntry) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.audit = append(r.audit, e.Actor+" "+e.Detail)
			return nil
		},
		ContainerDetails: func(ctx context.Context) ([]ContainerDetail, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.details, nil
		},
		ContainerResolve: func(ctx context.Context, name string) (ContainerFacts, string, bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.resolved = append(r.resolved, name)
			if r.resolveE != nil {
				return ContainerFacts{}, "", false, r.resolveE
			}
			id, ok := r.ids[name]
			if !ok {
				id = cid(name)
			}
			c := r.canon[name]
			if c == "" {
				c = name
			}
			f := factsOf(id)
			if r.facts != nil {
				f = r.facts(f)
			}
			return f, c, r.labelled[name], nil
		},
		ContainerVerify: func(ctx context.Context, id, name string) error {
			r.mu.Lock()
			r.verified = append(r.verified, id+" "+name)
			fn := r.verifyFn
			r.mu.Unlock()
			if fn != nil {
				return fn(id, name)
			}
			return nil
		},
		ContainerExec: func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
			r.mu.Lock()
			r.execs = append(r.execs, execCall{verb, timeoutS, id})
			fn := r.execFn
			r.mu.Unlock()
			if fn != nil {
				return fn(ctx, verb, timeoutS, id)
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.notice = func(id string, n protocol.EventNotice) {
		r.mu.Lock()
		r.events[id] = append(r.events[id], n)
		r.mu.Unlock()
	}
	r.s = s
	r.add("ctl", scope, manifest.PermDockerControl, manifest.PermDockerRead)
	return r
}

func (r *ctlRig) add(id string, scope manifest.Scope, perms ...manifest.Permission) {
	r.t.Helper()
	m := manifest.Manifest{ID: id, Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	r.inv.add(plugin.Installed{ID: id, Version: "1.0.0", State: plugin.StateEnabled, Granted: perms, GrantedScope: scope, Manifest: m})
	if _, err := r.s.Registrar.Register(id, perms, false); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.s.Host.Hello(id, identityReq(r.t, m)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ctlRig) ticket(verb, target string) string {
	r.t.Helper()
	tk, err := r.s.Actions.Mint(Ticket{Plugin: "ctl", Perm: manifest.PermDockerControl, Verb: verb, Target: target, User: "alice", Via: "web"})
	if err != nil {
		r.t.Fatal(err)
	}
	return tk
}

func (r *ctlRig) do(verb, name string, timeoutS int, ticket string) (protocol.ContainerActionResponse, error) {
	return r.s.Host.ContainerAction("ctl", protocol.ContainerActionRequest{Name: name, Verb: verb, TimeoutS: timeoutS, Ticket: ticket})
}

func (r *ctlRig) verifies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.verified...)
}

func (r *ctlRig) clicked(verb, name string) (protocol.ContainerActionResponse, error) {
	return r.do(verb, name, 0, r.ticket(verb, name))
}

func (r *ctlRig) snapshot() (audit, resolved []string, execs []execCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.audit...), append([]string(nil), r.resolved...), append([]execCall(nil), r.execs...)
}

func (r *ctlRig) waitJob(id string) protocol.JobStatus {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, err := r.s.Jobs.Status("ctl", id)
		if err != nil {
			r.t.Fatal(err)
		}
		if audit, _, _ := r.snapshot(); st.State != protocol.JobRunning && r.inflight() == 0 && resultsAudited(audit) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("job %s did not end", id)
	return protocol.JobStatus{}
}

func (r *ctlRig) inflight() int {
	r.s.Actions.mu.Lock()
	defer r.s.Actions.mu.Unlock()
	return r.s.Actions.inflight["ctl"]
}

func (r *ctlRig) busy(target string) bool {
	r.s.Actions.mu.Lock()
	defer r.s.Actions.mu.Unlock()
	return r.s.Actions.busy[string(KindContainer)+"\x00"+target]
}

func resultsAudited(audit []string) bool {
	allowed, results := 0, 0
	for _, l := range audit {
		switch {
		case strings.HasSuffix(l, ": allowed"):
			allowed++
		case strings.Contains(l, ": ok ("), strings.Contains(l, ": failed: "):
			results++
		}
	}
	return results >= allowed
}

func hasLine(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func TestContainerActionNeedsPermission(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.add("reader", ctlScope(true, allVerbs, "all"), manifest.PermDockerRead)
	_, err := r.s.Host.ContainerAction("reader", protocol.ContainerActionRequest{Name: "web-1", Verb: "start"})
	if !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	if _, resolved, execs := r.snapshot(); len(resolved) != 0 || len(execs) != 0 {
		t.Fatalf("seams called: %v %v", resolved, execs)
	}
}

func TestContainerActionNeedsTicketOrUnattended(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, allVerbs, "all"))
	if _, err := r.do("start", "web-1", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("%v", err)
	}
	if _, err := r.do("start", "web-1", 0, "forged"); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("%v", err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("ran without a ticket: %v", execs)
	}
	if _, err := r.clicked("start", "web-1"); err != nil {
		t.Fatal(err)
	}
	u := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	if _, err := u.do("start", "web-1", 0, ""); err != nil {
		t.Fatal(err)
	}
	audit, _, execs := u.snapshot()
	if len(execs) != 1 || !hasLine(audit, "unattended docker.control start web-1: ok") {
		t.Fatalf("%v %v", execs, audit)
	}
}

func TestVerbMustBeGranted(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, []string{"start", "stop", "restart"}, "all"))
	if _, err := r.clicked("kill", "web-1"); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "outside this plugin's grant") {
		t.Fatalf("%v", err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
}

func TestUnknownVerbRefused(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	for _, v := range []string{"rm", "exec", "start -a", "", "START", "kill -s TERM"} {
		if _, err := r.do(v, "web-1", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%q: %v", v, err)
		}
	}
	if _, resolved, execs := r.snapshot(); len(execs) != 0 || len(resolved) != 0 {
		t.Fatalf("%v %v", resolved, execs)
	}
}

func TestNameShapeAndInventory(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.core.mon.Containers = append(r.core.mon.Containers, core.MonitoringContainerView{Name: "-f"}, core.MonitoringContainerView{Name: "a b"},
		core.MonitoringContainerView{Name: "$(x)"}, core.MonitoringContainerView{Name: "../x"})
	for _, n := range []string{"-f", "a b", "$(x)", "../x", cid("web-1"), "ghost", "", strings.Repeat("a", 129), "/web-1", "web-1\n"} {
		_, err := r.do("start", n, 0, "")
		if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a container this plugin may control") {
			t.Errorf("%q: %v", n, err)
		}
	}
	if _, resolved, _ := r.snapshot(); len(resolved) != 0 {
		t.Fatalf("resolved %q", resolved)
	}
}

func TestTargetMustMatchGrant(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, allVerbs, "web-*"))
	if _, err := r.clicked("start", "db"); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a container this plugin may control") {
		t.Fatalf("%v", err)
	}
	if _, err := r.clicked("start", "web-1"); err != nil {
		t.Fatal(err)
	}
	l := newCtlRig(t, ctlScope(false, allVerbs, "label"))
	if _, err := l.clicked("start", "unl"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("unlabelled: %v", err)
	}
	if _, err := l.clicked("start", "lab"); err != nil {
		t.Fatal(err)
	}
	n := newCtlRig(t, ctlScope(true, allVerbs))
	for _, name := range ctlNames {
		if _, err := n.do("start", name, 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, execs := n.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
}

func TestOwnContainerRefused(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.own = Own{ContainerID: cid("web-1")}
	if _, err := r.do("restart", "web-1", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "Trinetra's own container") {
		t.Fatalf("%v", err)
	}
	r.own = Own{Unknown: true}
	if _, err := r.do("start", "db", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "container control is off") {
		t.Fatalf("%v", err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
}

func TestContainerFactsComeFromInspect(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	peer := cid("peer")
	r.own = Own{ContainerID: peer}
	for _, id := range []string{"", cid("db")[:12], strings.ToUpper(cid("db"))} {
		r.ids["db"] = id
		if _, err := r.do("start", "db", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "64-character") {
			t.Errorf("id %q: %v", id, err)
		}
	}
	delete(r.ids, "db")
	r.s.Host.d.ContainerResolve = func(ctx context.Context, name string) (ContainerFacts, string, bool, error) {
		f := factsOf(cid(name))
		f.NetworkMode = "container:" + peer
		return f, name, false, nil
	}
	_, err := r.s.Host.ContainerAction("ctl", protocol.ContainerActionRequest{Name: "db", Verb: "start"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "shares Trinetra's network") {
		t.Fatalf("network peer: %v", err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
}

func TestActsOnResolvedIDNotName(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "label"))
	first := cid("lab")
	if _, err := r.do("start", "lab", 0, ""); err != nil {
		t.Fatal(err)
	}
	second := cid("lab-recreated")
	r.ids["lab"] = second
	if _, err := r.do("pause", "lab", 0, ""); err != nil {
		t.Fatal(err)
	}
	r.labelled["lab"] = false
	r.ids["lab"] = cid("lab-third")
	if _, err := r.do("unpause", "lab", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("label dropped on recreate: %v", err)
	}
	_, resolved, execs := r.snapshot()
	if len(resolved) != 3 || len(execs) != 2 || execs[0] != (execCall{"start", 0, first}) || execs[1] != (execCall{"pause", 0, second}) {
		t.Fatalf("%v %+v", resolved, execs)
	}
}

func TestTargetIsCanonicalName(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	id := cid("web-1")
	r.core.mon.Containers = append(r.core.mon.Containers, core.MonitoringContainerView{Name: id[:12]}, core.MonitoringContainerView{Name: id})
	r.canon[id[:12]], r.canon[id] = "web-1", "web-1"
	r.ids[id[:12]], r.ids[id] = id, id
	for _, n := range []string{id[:12], id, "/web-1"} {
		if _, err := r.do("start", n, 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "is not a container this plugin may control") {
			t.Errorf("%q: %v", n, err)
		}
	}
	r.canon["web-1"] = "web-2"
	if _, err := r.do("start", "web-1", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "web-1 is not a container this plugin may control") {
		t.Fatalf("%v", err)
	}
	if audit, _, execs := r.snapshot(); len(execs) != 0 || hasLine(audit, ": allowed") || !hasLine(audit, "start web-1: refused: plugin: permission denied: web-1 is not a container") {
		t.Fatalf("reached Begin: %v %v", audit, execs)
	}
	r.canon["web-1"] = ""
	r.deny = []string{"web-1"}
	for _, n := range []string{"web-1", id[:12], id} {
		if _, err := r.do("start", n, 0, ""); err == nil {
			t.Errorf("%q ran on a denied container", n)
		}
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
	r.deny = nil
	r.core.mon.Containers = r.core.mon.Containers[:len(ctlNames)]
	release := make(chan struct{})
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		<-release
		return nil, nil
	}
	resp, err := r.do("stop", "web-1", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.busy("web-1") {
		t.Fatal("busy key does not carry web-1")
	}
	close(release)
	r.waitJob(resp.Job)
	audit, _, _ := r.snapshot()
	if !hasLine(audit, "docker.control stop web-1: allowed") || !hasLine(audit, "docker.control stop web-1: ok") {
		t.Fatalf("%v", audit)
	}
}

func TestEndRunsWhenJobStartFails(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	release := make(chan struct{})
	defer close(release)
	for i := range protocol.MaxJobsPerPlugin {
		if _, err := r.s.Jobs.Start("ctl", KindContainer, "seed-"+string(rune('a'+i)), JobOpts{}, func(ctx context.Context, _ io.Writer) (any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	before := r.inflight()
	_, err := r.do("stop", "web-2", 0, "")
	if !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("%v", err)
	}
	audit, _, execs := r.snapshot()
	if !hasLine(audit, "docker.control stop web-2: allowed") || !hasLine(audit, "docker.control stop web-2: failed: "+protocol.ErrBusy.Error()+": target busy or job limit reached") {
		t.Fatalf("Jobs.Start not reached or End not run: %v", audit)
	}
	if len(execs) != 0 || r.busy("web-2") || r.inflight() != before {
		t.Fatalf("execs %v busy %v inflight %d", execs, r.busy("web-2"), r.inflight())
	}
	if _, err := r.do("start", "web-2", 0, ""); err != nil {
		t.Fatalf("start after a failed job start: %v", err)
	}
}

func TestEndRunsWhenJobRunnerStopped(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.s.Jobs.StopAll()
	if _, err := r.do("restart", "web-1", 0, ""); err == nil || !strings.Contains(err.Error(), "job runner stopped") {
		t.Fatalf("%v", err)
	}
	if audit, _, _ := r.snapshot(); !hasLine(audit, "docker.control restart web-1: failed: job runner stopped") || r.busy("web-1") || r.inflight() != 0 {
		t.Fatalf("%v", audit)
	}
}

func TestEndRunsWhenSeamPanics(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.add("watcher", nil2(), manifest.PermDockerRead)
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) { panic("boom") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic swallowed")
			}
		}()
		_, _ = r.do("start", "web-1", 0, "")
	}()
	audit, _, _ := r.snapshot()
	if !hasLine(audit, "docker.control start web-1: failed: panicked") || r.busy("web-1") || r.inflight() != 0 {
		t.Fatalf("%v", audit)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, evs := range r.events {
		for _, e := range evs {
			if e.Kind == protocol.EventContainerAction {
				t.Fatalf("%s got %+v", id, e)
			}
		}
	}
}

func nil2() manifest.Scope { return manifest.Scope{} }

func TestInlineVerbsReturnNoJob(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	var deadline time.Duration
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Error("no deadline")
		}
		deadline = time.Until(dl)
		return nil, nil
	}
	for i, v := range []string{"start", "pause", "unpause", "kill"} {
		resp, err := r.do(v, ctlNames[i], 0, "")
		if err != nil || resp.Job != "" {
			t.Fatalf("%s: %+v %v", v, resp, err)
		}
		if deadline <= 7*time.Second || deadline > 8*time.Second {
			t.Fatalf("%s deadline %v", v, deadline)
		}
	}
	audit, _, execs := r.snapshot()
	if len(execs) != 4 || execs[3] != (execCall{"kill", 0, cid("lab")}) || !hasLine(audit, "docker.control kill lab: ok") {
		t.Fatalf("%+v %v", execs, audit)
	}
}

func TestStopAndRestartReturnJob(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	for _, c := range []struct {
		verb, name string
		t, want    int
	}{{"stop", "web-1", 0, 10}, {"restart", "db", 300, 300}, {"stop", "lab", 1, 1}} {
		resp, err := r.do(c.verb, c.name, c.t, "")
		if err != nil || resp.Job == "" {
			t.Fatalf("%v: %+v %v", c, resp, err)
		}
		if st := r.waitJob(resp.Job); st.State != protocol.JobOK {
			t.Fatalf("%+v", st)
		}
		_, _, execs := r.snapshot()
		if got := execs[len(execs)-1]; got != (execCall{c.verb, c.want, cid(c.name)}) {
			t.Fatalf("%+v", got)
		}
		if audit, _, _ := r.snapshot(); !hasLine(audit, "docker.control "+c.verb+" "+c.name+": ok") {
			t.Fatalf("%v", audit)
		}
	}
}

func TestStopJobFailureIsAudited(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		return nil, errors.New("Error response from daemon: no such container\nsecond line")
	}
	resp, err := r.do("stop", "db", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(resp.Job); st.State != protocol.JobFailed || strings.Contains(st.Output, "second line") {
		t.Fatalf("%+v", st)
	}
	if audit, _, _ := r.snapshot(); !hasLine(audit, "docker.control stop db: failed: Error response from daemon: no such container (") {
		t.Fatalf("%v", audit)
	}
}

func TestJobFinishesAfterCallerGone(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, allVerbs, "all"))
	started, release := make(chan struct{}), make(chan struct{})
	var cancelled bool
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		close(started)
		<-release
		cancelled = ctx.Err() != nil
		return nil, nil
	}
	dir := sockDir(t)
	if err := r.s.Listen(dir); err != nil {
		t.Fatal(err)
	}
	tok, err := r.s.Registrar.Register("ctl", []manifest.Permission{manifest.PermDockerControl, manifest.PermDockerRead}, false)
	if err != nil {
		t.Fatal(err)
	}
	c, herr := dialHost(t, r.s.HostSocket(), tok)
	if herr != "" {
		t.Fatal(herr)
	}
	if resp := c.call(t, protocol.MethodHello, protocol.HelloRequest{HostAPI: "^1.3", PluginID: "ctl", PluginVersion: "1.0.0"}); resp.Error != "" {
		t.Fatal(resp.Error)
	}
	resp := c.call(t, protocol.MethodContainerAction, protocol.ContainerActionRequest{Name: "web-1", Verb: "restart", Ticket: r.ticket("restart", "web-1")})
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	var out protocol.ContainerActionResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil || out.Job == "" {
		t.Fatalf("%s %v", resp.Result, err)
	}
	<-started
	c.conn.Close()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if st := r.waitJob(out.Job); st.State != protocol.JobOK || cancelled {
		t.Fatalf("%+v cancelled %v", st, cancelled)
	}
	if audit, _, _ := r.snapshot(); !hasLine(audit, "alice docker.control restart web-1: ok") {
		t.Fatalf("%v", audit)
	}
}

func TestTimeoutBounds(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	for _, c := range []struct {
		verb string
		t    int
	}{{"stop", protocol.MaxStopTimeoutS + 1}, {"restart", -1}, {"start", 5}, {"kill", 1}, {"pause", protocol.MaxStopTimeoutS}} {
		if _, err := r.do(c.verb, "web-1", c.t, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "timeout") {
			t.Errorf("%v: %v", c, err)
		}
	}
	if _, resolved, _ := r.snapshot(); len(resolved) != 0 {
		t.Fatalf("%v", resolved)
	}
	resp, err := r.do("stop", "web-1", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	r.waitJob(resp.Job)
	if _, _, execs := r.snapshot(); len(execs) != 1 || execs[0].timeoutS != protocol.DefaultStopTimeoutS {
		t.Fatalf("%+v", execs)
	}
}

func TestContainerActionEvent(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, allVerbs, "all"))
	r.add("watcher", nil2(), manifest.PermDockerRead)
	r.add("other", nil2(), manifest.PermMetricsRead)
	if _, err := r.clicked("start", "web-1"); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events["other"]) != 0 {
		t.Fatalf("leaked to a plugin without docker.read: %+v", r.events["other"])
	}
	evs := r.events["watcher"]
	if len(evs) != 1 || evs[0].Kind != protocol.EventContainerAction {
		t.Fatalf("%+v", evs)
	}
	var p map[string]string
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p["plugin"] != "ctl" || p["verb"] != "start" || p["target"] != "web-1" || p["user"] != "alice" {
		t.Fatalf("%v", p)
	}
}

func TestDockerErrorFirstLineOnly(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	long := strings.Repeat("é", 600) + "\n" + strings.Repeat("secret ", 200)
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		return nil, errors.New(long)
	}
	_, err := r.do("start", "web-1", 0, "")
	if err == nil || len(err.Error()) > 512 || strings.Contains(err.Error(), "secret") || !strings.HasPrefix(err.Error(), "é") || !utf8.ValidString(err.Error()) {
		t.Fatalf("%d %q", len(err.Error()), err)
	}
	r.s.Host.d.ContainerResolve = func(context.Context, string) (ContainerFacts, string, bool, error) {
		return ContainerFacts{}, "", false, errors.New("Error: No such container: web-2\nmore")
	}
	if _, err := r.do("start", "web-2", 0, ""); err == nil || err.Error() != "Error: No such container: web-2" {
		t.Fatalf("%v", err)
	}
}

func TestPrecheckRefusesBeforeResolve(t *testing.T) {
	r := newCtlRig(t, ctlScope(false, []string{"start", "stop"}, "web-*"))
	r.deny = []string{"web-2"}
	tk := r.ticket("start", "web-1")
	for _, c := range []struct {
		verb, name, ticket, want string
	}{
		{"start", "web-1", "", "needs an admin's click"},
		{"start", "web-1", "forged", "expired, spent or issued for another action"},
		{"stop", "web-1", tk, "expired, spent or issued for another action"},
		{"start", "db", tk, "expired, spent or issued for another action"},
		{"kill", "web-1", tk, "outside this plugin's grant"},
		{"start", "web-2", r.ticket("start", "web-2"), "plugins.control_deny lists web-2"},
		{"start", "db", r.ticket("start", "db"), "is not a container this plugin may control"},
	} {
		if _, err := r.do(c.verb, c.name, 0, c.ticket); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	audit, resolved, execs := r.snapshot()
	if len(resolved) != 0 || len(execs) != 0 || len(audit) != 7 || !hasLine(audit, "unattended docker.control start web-1: refused: ") {
		t.Fatalf("resolved %v execs %v audit %v", resolved, execs, audit)
	}
	if _, err := r.do("start", "web-1", 0, tk); err != nil {
		t.Fatalf("the pre-check spent the ticket: %v", err)
	}
	if r.inflight() != 0 || r.busy("web-1") {
		t.Fatal("slot left taken")
	}
}

func TestPrecheckPeeksUnattendedCap(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	for range protocol.UnattendedPerTargetHour {
		if _, err := r.do("start", "web-1", 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	_, before, _ := r.snapshot()
	if _, err := r.do("start", "web-1", 0, ""); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	if _, after, _ := r.snapshot(); len(after) != len(before) {
		t.Fatal("resolved past the cap")
	}
}

func TestInlineDeadlineIsNamed(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	old := containerInlineDeadline
	containerInlineDeadline = 50 * time.Millisecond
	t.Cleanup(func() { containerInlineDeadline = old })
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	}
	if _, err := r.do("start", "web-1", 0, ""); err == nil || err.Error() != "timed out after 50ms" {
		t.Fatalf("%v", err)
	}
	if audit, _, _ := r.snapshot(); !hasLine(audit, "docker.control start web-1: failed: timed out after 50ms (") {
		t.Fatalf("%v", audit)
	}
	r.s.Host.d.ContainerResolve = func(ctx context.Context, _ string) (ContainerFacts, string, bool, error) {
		<-ctx.Done()
		return ContainerFacts{}, "", false, errors.New("signal: killed")
	}
	if _, err := r.do("start", "web-2", 0, ""); err == nil || err.Error() != "timed out after 50ms" {
		t.Fatalf("resolve: %v", err)
	}
}
