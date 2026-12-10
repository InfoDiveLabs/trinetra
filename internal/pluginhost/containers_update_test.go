package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	shopID1 = strings.Repeat("a", 64)
	shopID2 = strings.Repeat("b", 64)
	blogID  = strings.Repeat("c", 64)
)

func shopFacts(id string) ContainerFacts {
	return ContainerFacts{ID: id, HostnamePath: "/var/lib/docker/containers/" + id + "/hostname", HostsPath: "/var/lib/docker/containers/" + id + "/hosts",
		ResolvConfPath: "/var/lib/docker/containers/" + id + "/resolv.conf", NetworkMode: "bridge"}
}

type updRig struct {
	t        *testing.T
	s        *Service
	inv      *fakeInv
	mu       sync.Mutex
	own      Own
	audit    []string
	details  []ContainerDetail
	projects map[string]ComposeProject
	lookups  []string
	checks   []string
	steps    []string
	checkFn  func(p ComposeProject) error
	projErr  error
	runFn    func(ctx context.Context, p ComposeProject, step string, out io.Writer) error
	pruneFn  func(ctx context.Context) error
	events   []protocol.EventNotice
	state    string
	journal  *memJournal
}

func updScope(unattended bool, targets ...string) manifest.Scope {
	return manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerUpdate: {Verbs: []string{"update"}, Targets: targets, Unattended: unattended},
		manifest.PermDockerPrune:  {Verbs: []string{"dangling", "unused"}, Unattended: true},
	}}
}

func newUpdRig(t *testing.T, scope manifest.Scope) *updRig {
	t.Helper()
	r := &updRig{t: t, inv: newFakeInv(),
		details: []ContainerDetail{
			{ID: shopID1, Name: "shop-web-1", Labels: map[string]string{"com.docker.compose.project": "shop"}},
			{ID: shopID2, Name: "shop-db-1", Labels: map[string]string{"com.docker.compose.project": "shop"}},
			{ID: blogID, Name: "blog-web-1", Labels: map[string]string{"com.docker.compose.project": "blog"}},
		},
		projects: map[string]ComposeProject{
			"shop": {Name: "shop", WorkingDir: "/srv/shop", Files: []string{"/srv/shop/compose.yaml", "/srv/shop/compose.prod.yaml"},
				Containers: []ProjectContainer{{Name: "shop-web-1", ContainerFacts: shopFacts(shopID1)}, {Name: "shop-db-1", ContainerFacts: shopFacts(shopID2)}}},
			"blog": {Name: "blog", WorkingDir: "/srv/blog", Files: []string{"/srv/blog/compose.yaml"},
				Containers: []ProjectContainer{{Name: "blog-web-1", ContainerFacts: shopFacts(blogID)}}},
		},
	}
	r.state = t.TempDir()
	r.journal = &memJournal{}
	s, err := NewService(ServiceDeps{
		StateDir: r.state, Inventory: func() plugin.Inventory { return r.inv }, Core: &fakeCore{}, NodeID: "n1", CoreVersion: "v1", Errors: r.journal,
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
		Own: func() Own { r.mu.Lock(); defer r.mu.Unlock(); return r.own },
		Audit: func(e plugin.AuditEntry) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.audit = append(r.audit, e.Actor+" "+e.Detail)
			return nil
		},
		ContainerDetails: func(context.Context) ([]ContainerDetail, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.details, nil
		},
		ComposeProject: func(ctx context.Context, name string) (ComposeProject, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.lookups = append(r.lookups, name)
			if r.projErr != nil {
				return ComposeProject{}, r.projErr
			}
			p, ok := r.projects[name]
			if !ok {
				return ComposeProject{}, fmt.Errorf("no Compose project named %s", name)
			}
			return p, nil
		},
		ComposeCheck: func(p ComposeProject) error {
			r.mu.Lock()
			r.checks = append(r.checks, p.Name)
			fn := r.checkFn
			r.mu.Unlock()
			if fn != nil {
				return fn(p)
			}
			return nil
		},
		ComposeRun: func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
			r.mu.Lock()
			r.steps = append(r.steps, step+" "+p.Name+" "+strings.Join(p.Files, ","))
			fn := r.runFn
			r.mu.Unlock()
			if fn != nil {
				return fn(ctx, p, step, out)
			}
			return nil
		},
		DockerPrune: func(ctx context.Context, what string, out io.Writer) error {
			r.mu.Lock()
			fn := r.pruneFn
			r.mu.Unlock()
			if fn != nil {
				return fn(ctx)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r.s = s
	r.add("up", scope, manifest.PermDockerUpdate, manifest.PermDockerPrune)
	return r
}

func (r *updRig) add(id string, scope manifest.Scope, perms ...manifest.Permission) {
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

func (r *updRig) update(project, ticket string) (protocol.ComposeUpdateResponse, error) {
	return r.s.Host.ComposeUpdate("up", protocol.ComposeUpdateRequest{Project: project, Ticket: ticket})
}

func (r *updRig) ticket(project string) string {
	r.t.Helper()
	tk, err := r.s.Actions.Mint(Ticket{Plugin: "up", Perm: manifest.PermDockerUpdate, Verb: "update", Target: project, User: "alice", Via: "web"})
	if err != nil {
		r.t.Fatal(err)
	}
	return tk
}

func (r *updRig) snapshot() (audit, lookups, checks, steps []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.audit...), append([]string(nil), r.lookups...), append([]string(nil), r.checks...), append([]string(nil), r.steps...)
}

func (r *updRig) busy(key string) bool {
	r.s.Actions.mu.Lock()
	defer r.s.Actions.mu.Unlock()
	return r.s.Actions.busy[key] || r.s.Actions.inflight["up"] != 0
}

func (r *updRig) wait(id string) protocol.JobStatus {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		st, err := r.s.Jobs.Status("up", id)
		if err != nil {
			r.t.Fatal(err)
		}
		if audit, _, _, _ := r.snapshot(); st.State != protocol.JobRunning && !r.busy("project\x00shop") && !r.busy("host\x00host") && resultsAudited(audit) {
			return st
		}
	}
	r.t.Fatalf("job %s did not end", id)
	return protocol.JobStatus{}
}

func TestUpdateNeedsPermission(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.add("reader", updScope(true, "all"), manifest.PermDockerRead, manifest.PermDockerControl)
	if _, err := r.s.Host.ComposeUpdate("reader", protocol.ComposeUpdateRequest{Project: "shop"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	if _, lookups, checks, steps := r.snapshot(); len(lookups)+len(checks)+len(steps) != 0 {
		t.Fatalf("%v %v %v", lookups, checks, steps)
	}
}

func TestUpdateProjectMustBeGrantedAndKnown(t *testing.T) {
	r := newUpdRig(t, updScope(true, "shop", "gone"))
	for _, c := range []struct{ project, want string }{
		{"blog", "blog is not a Compose project this plugin may update"},
		{"gone", "gone is not a Compose project this plugin may update"},
		{"../x", "is not a Compose project this plugin may update"},
		{"-f", "is not a Compose project this plugin may update"},
		{"A", "is not a Compose project this plugin may update"},
		{"", "is not a Compose project this plugin may update"},
		{"shop ", "is not a Compose project this plugin may update"},
		{strings.Repeat("a", 65), "is not a Compose project this plugin may update"},
	} {
		if _, err := r.update(c.project, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v", c.project, err)
		}
	}
	if _, err := r.update("shop", "nope"); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("bad ticket: %v", err)
	}
	if _, lookups, checks, steps := r.snapshot(); len(lookups)+len(checks)+len(steps) != 0 {
		t.Fatalf("a compose seam ran: %v %v %v", lookups, checks, steps)
	}
}

func TestComposeFilesComeFromLabels(t *testing.T) {
	r := newUpdRig(t, updScope(false, "all"))
	res, err := r.update("shop", r.ticket("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if st := r.wait(res.Job); st.State != protocol.JobOK {
		t.Fatalf("%+v", st)
	}
	audit, lookups, checks, steps := r.snapshot()
	want := []string{"pull shop /srv/shop/compose.yaml,/srv/shop/compose.prod.yaml", "up shop /srv/shop/compose.yaml,/srv/shop/compose.prod.yaml"}
	if strings.Join(steps, "|") != strings.Join(want, "|") || strings.Join(lookups, ",") != "shop" || len(checks) != 3 {
		t.Fatalf("steps %v lookups %v checks %v", steps, lookups, checks)
	}
	if !hasLine(audit, "alice docker.update update shop: allowed") || !hasLine(audit, "alice docker.update update shop: ok") {
		t.Fatalf("%v", audit)
	}
}

func TestUpdateProjectIsCanonical(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	p := r.projects["shop"]
	p.Name = "shop2"
	r.projects["shop"] = p
	if _, err := r.update("shop", ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "shop is not a Compose project this plugin may update") {
		t.Fatalf("%v", err)
	}
	if _, _, checks, steps := r.snapshot(); len(checks)+len(steps) != 0 {
		t.Fatalf("%v %v", checks, steps)
	}
}

func TestOwnProjectRefused(t *testing.T) {
	cases := map[string]func(r *updRig){
		"own id": func(r *updRig) { r.own = Own{ContainerID: shopID2} },
		"network peer": func(r *updRig) {
			r.own = Own{ContainerID: blogID}
			p := r.projects["shop"]
			p.Containers[1].NetworkMode = "container:" + blogID
			r.projects["shop"] = p
		},
		"hostname under anchor": func(r *updRig) {
			r.own = Own{ContainerID: blogID}
			p := r.projects["shop"]
			p.Containers[0].HostnamePath = "/var/lib/docker/containers/" + blogID + "/hostname"
			r.projects["shop"] = p
		},
		"short id": func(r *updRig) {
			p := r.projects["shop"]
			p.Containers[0].ID = shopID1[:12]
			r.projects["shop"] = p
		},
		"no containers": func(r *updRig) {
			p := r.projects["shop"]
			p.Containers = nil
			r.projects["shop"] = p
		},
		"deny lists a container": func(r *updRig) {
			r.s.Actions.d.Deny = func() []string { return []string{"shop-db*"} }
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := newUpdRig(t, updScope(true, "all"))
			r.projects["shop"] = ComposeProject{Name: "shop", WorkingDir: "/srv/shop", Files: []string{"/srv/shop/compose.yaml"},
				Containers: []ProjectContainer{{Name: "shop-web-1", ContainerFacts: shopFacts(shopID1)}, {Name: "shop-db-1", ContainerFacts: shopFacts(shopID2)}}}
			mutate(r)
			if _, err := r.update("shop", ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "shop is protected") && !strings.Contains(err.Error(), "no containers") {
				t.Fatalf("%v", err)
			}
			audit, _, checks, steps := r.snapshot()
			if len(checks)+len(steps) != 0 || r.busy("project\x00shop") {
				t.Fatalf("%v %v", checks, steps)
			}
			if !hasLine(audit, "docker.update update shop: refused:") {
				t.Fatalf("refusal not audited: %v", audit)
			}
		})
	}
}

func TestUpdateRefusedWhenOwnUnknown(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.own = Own{Unknown: true}
	_, err := r.update("shop", "")
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "Trinetra cannot identify its own container or rule one out; container control is off") {
		t.Fatalf("%v", err)
	}
	if _, lookups, checks, steps := r.snapshot(); len(lookups)+len(checks)+len(steps) != 0 {
		t.Fatalf("a compose seam ran: %v %v %v", lookups, checks, steps)
	}
	if reason, ok := Protected(KindProject, "shop", ContainerFacts{}, Own{}, nil); !ok {
		t.Fatalf("zero Own refused: %s", reason)
	}
	if _, ok := Protected(KindProject, "shop", ContainerFacts{}, Own{Unknown: true}, nil); ok {
		t.Fatal("KindProject allowed with Own.Unknown")
	}
}

func TestUpdateEndRunsWhenJobStartFails(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	release := make(chan struct{})
	var seeds []string
	for i := range protocol.MaxJobsPerPlugin {
		id, err := r.s.Jobs.Start("up", KindContainer, fmt.Sprintf("seed-%d", i), JobOpts{}, func(ctx context.Context, _ io.Writer) (any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, id)
	}
	if _, err := r.update("shop", ""); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("%v", err)
	}
	audit, _, _, steps := r.snapshot()
	if !hasLine(audit, "docker.update update shop: allowed") || !hasLine(audit, "docker.update update shop: failed: "+protocol.ErrBusy.Error()+": target busy or job limit reached") {
		t.Fatalf("Jobs.Start not reached or End not run: %v", audit)
	}
	if len(steps) != 0 || r.busy("project\x00shop") || r.busy("host\x00host") {
		t.Fatalf("steps %v, left busy", steps)
	}
	close(release)
	for _, id := range seeds {
		r.wait(id)
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatalf("a later update: %v", err)
	}
	r.wait(res.Job)

	r.s.Jobs.StopAll()
	if _, err := r.update("shop", ""); err == nil || !strings.Contains(err.Error(), "job runner stopped") {
		t.Fatalf("%v", err)
	}
	if audit, _, _, _ := r.snapshot(); !hasLine(audit, "docker.update update shop: failed: job runner stopped") || r.busy("project\x00shop") {
		t.Fatalf("%v", audit)
	}
}

func TestUpNotRunWhenPullFails(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		_, _ = io.WriteString(out, "pulling\n")
		if step == "pull" {
			return errors.New("Error response from daemon: manifest unknown\n" + strings.Repeat("x", 2048))
		}
		return nil
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	st := r.wait(res.Job)
	audit, _, _, steps := r.snapshot()
	if st.State != protocol.JobFailed || len(steps) != 1 || !strings.HasPrefix(steps[0], "pull ") || !strings.Contains(st.Output, "pulling") {
		t.Fatalf("%+v %v", st, steps)
	}
	if !hasLine(audit, "docker.update update shop: failed: Error response from daemon: manifest unknown (") {
		t.Fatalf("%v", audit)
	}
}

func TestFilesRecheckedBeforeUp(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	pulled := false
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		if step == "pull" {
			r.mu.Lock()
			pulled = true
			r.mu.Unlock()
		}
		return nil
	}
	r.checkFn = func(p ComposeProject) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if pulled {
			return errors.New("compose file /srv/shop/compose.yaml is writable by group or others")
		}
		return nil
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	st := r.wait(res.Job)
	audit, _, checks, steps := r.snapshot()
	if st.State != protocol.JobFailed || len(steps) != 1 || len(checks) != 3 || !strings.Contains(st.Output, "project shop does not pass the Compose file check; see the audit log") || strings.Contains(st.Output, "/") {
		t.Fatalf("%+v %v %v", st, steps, checks)
	}
	if !hasLine(audit, "docker.update update shop: failed: compose file /srv/shop/compose.yaml is writable by group or others") {
		t.Fatalf("%v", audit)
	}
}

func TestComposeCheckRefusesBeforeBegin(t *testing.T) {
	r := newUpdRig(t, updScope(false, "all"))
	r.checkFn = func(p ComposeProject) error {
		return errors.New("compose file /srv/shop/compose.yaml was not found")
	}
	tk := r.ticket("shop")
	_, err := r.update("shop", tk)
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "project shop does not pass the Compose file check; see the audit log") || strings.Contains(err.Error(), "/") {
		t.Fatalf("%v", err)
	}
	audit, _, _, steps := r.snapshot()
	if len(steps) != 0 || hasLine(audit, "allowed") || !hasLine(audit, "alice docker.update update shop: refused: compose file /srv/shop/compose.yaml was not found") {
		t.Fatalf("%v %v", steps, audit)
	}
	r.checkFn = nil
	res, err := r.update("shop", tk)
	if err != nil {
		t.Fatalf("the ticket was spent by a refusal: %v", err)
	}
	r.wait(res.Job)
}

func TestComposeStepTimeouts(t *testing.T) {
	if composeStepTimeout["pull"] != 15*time.Minute || composeStepTimeout["up"] != 5*time.Minute || composeJobTimeout <= 20*time.Minute {
		t.Fatalf("%v %v", composeStepTimeout, composeJobTimeout)
	}
	r := newUpdRig(t, updScope(true, "all"))
	orig := composeStepTimeout
	composeStepTimeout = map[string]time.Duration{"pull": 20 * time.Millisecond, "up": time.Minute}
	t.Cleanup(func() { composeStepTimeout = orig })
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		<-ctx.Done()
		return errors.New("signal: killed")
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if st := r.wait(res.Job); st.State != protocol.JobFailed || !strings.HasSuffix(st.Output, "\ndocker compose pull timed out after 20ms") {
		t.Fatalf("%+v", st)
	}
}

func TestOneUpdatePerProject(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	release := make(chan struct{})
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.update("shop", ""); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "already running on shop") {
		t.Fatalf("%v", err)
	}
	close(release)
	r.wait(res.Job)
	res, err = r.update("shop", "")
	if err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
	r.wait(res.Job)
}

func TestUpdateAndPruneExclude(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	release := make(chan struct{})
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Host.DockerPrune("up", protocol.DockerPruneRequest{What: "unused"}); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "already running on host") {
		t.Fatalf("prune during update: %v", err)
	}
	close(release)
	r.wait(res.Job)

	hold := make(chan struct{})
	r.pruneFn = func(ctx context.Context) error {
		select {
		case <-hold:
		case <-ctx.Done():
		}
		return nil
	}
	pr, err := r.s.Host.DockerPrune("up", protocol.DockerPruneRequest{What: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.update("shop", ""); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "already running on host") {
		t.Fatalf("update during prune: %v", err)
	}
	if _, _, _, steps := r.snapshot(); len(steps) != 2 {
		t.Fatalf("%v", steps)
	}
	close(hold)
	r.wait(pr.Job)
	res, err = r.update("shop", "")
	if err != nil {
		t.Fatalf("after the prune ended: %v", err)
	}
	r.wait(res.Job)
}

func TestUpdateEvent(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.s.Actions.d.Emit = func(kind string, perm manifest.Permission, payload any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.events = append(r.events, protocol.EventNotice{Kind: kind, Payload: []byte(fmt.Sprint(perm, payload))})
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	r.wait(res.Job)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) != 1 || r.events[0].Kind != protocol.EventContainerAction || !strings.Contains(string(r.events[0].Payload), "target:shop") || !strings.Contains(string(r.events[0].Payload), "verb:update") {
		t.Fatalf("%+v", r.events)
	}
}

type markedCheckErr struct{ error }

func (markedCheckErr) ComposeCheckFailed() {}

func TestComposeProjectPathsStayInAudit(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.projErr = markedCheckErr{errors.New("label com.docker.compose.project.environment_file /srv/shop/prod.env is not /srv/shop/.env")}
	_, err := r.update("shop", "")
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "does not pass the Compose file check") || strings.Contains(err.Error(), "/") {
		t.Fatalf("%v", err)
	}
	var m markedCheckErr
	if !errors.As(err, &m) {
		t.Fatalf("the check error is not reachable for the error report: %v", err)
	}
	if audit, _, _, _ := r.snapshot(); !hasLine(audit, "refused: label com.docker.compose.project.environment_file /srv/shop/prod.env") {
		t.Fatalf("%v", audit)
	}
}

type exitErr struct{ error }

func (exitErr) ComposeExit() int { return 3 }

func TestComposeFailureOutputStaysInAudit(t *testing.T) {
	r := newUpdRig(t, updScope(true, "all"))
	r.runFn = func(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
		if step == "up" {
			return exitErr{errors.New("docker compose up exited 3: reading /srv/shop/secret.env | Error: bad")}
		}
		_, _ = io.WriteString(out, "pulled\n")
		return nil
	}
	res, err := r.update("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	st := r.wait(res.Job)
	if st.State != protocol.JobFailed || !strings.Contains(st.Output, "pulled") || !strings.Contains(st.Output, "compose up failed for project shop (exit 3); see the audit log") || strings.Contains(st.Output, "/") {
		t.Fatalf("%+v", st)
	}
	if audit, _, _, _ := r.snapshot(); !hasLine(audit, "failed: docker compose up exited 3: reading /srv/shop/secret.env | Error: bad") {
		t.Fatalf("%v", audit)
	}
}
