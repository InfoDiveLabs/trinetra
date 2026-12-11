package pluginhost

import (
	"context"
	"encoding/json"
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

type pruneRig struct {
	t     *testing.T
	s     *Service
	inv   *fakeInv
	mu    sync.Mutex
	own   Own
	audit []string
	whats []string
	fn    func(ctx context.Context, what string, out io.Writer) error
}

func pruneScope(unattended bool, verbs ...string) manifest.Scope {
	return manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerPrune: {Verbs: verbs, Unattended: unattended},
	}}
}

func newPruneRig(t *testing.T, scope manifest.Scope) *pruneRig {
	t.Helper()
	r := &pruneRig{t: t, inv: newFakeInv()}
	s, err := NewService(ServiceDeps{
		StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return r.inv }, Core: &fakeCore{}, NodeID: "n1", CoreVersion: "v1",
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
		Own: func() Own { r.mu.Lock(); defer r.mu.Unlock(); return r.own },
		Audit: func(e plugin.AuditEntry) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.audit = append(r.audit, e.Actor+" "+e.Detail)
			return nil
		},
		DockerPrune: func(ctx context.Context, what string, out io.Writer) error {
			r.mu.Lock()
			r.whats = append(r.whats, what)
			fn := r.fn
			r.mu.Unlock()
			if fn != nil {
				return fn(ctx, what, out)
			}
			_, _ = io.WriteString(out, "Total reclaimed space: 0B\n")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r.s = s
	r.add("pr", scope, manifest.PermDockerPrune)
	return r
}

func (r *pruneRig) add(id string, scope manifest.Scope, perms ...manifest.Permission) {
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

func (r *pruneRig) prune(what, ticket string) (protocol.DockerPruneResponse, error) {
	return r.s.Host.DockerPrune("pr", protocol.DockerPruneRequest{What: what, Ticket: ticket})
}

func (r *pruneRig) ticket(what string) string {
	r.t.Helper()
	tk, err := r.s.Actions.Mint(Ticket{Plugin: "pr", Perm: manifest.PermDockerPrune, Verb: what, Target: "host", User: "alice", Via: "web"})
	if err != nil {
		r.t.Fatal(err)
	}
	return tk
}

func (r *pruneRig) snapshot() (audit, whats []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.audit...), append([]string(nil), r.whats...)
}

func (r *pruneRig) wait(id string) protocol.JobStatus {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		st, err := r.s.Jobs.Status("pr", id)
		if err != nil {
			r.t.Fatal(err)
		}
		if audit, _ := r.snapshot(); st.State != protocol.JobRunning && !r.hostBusy() && resultsAudited(audit) {
			return st
		}
	}
	r.t.Fatalf("job %s did not end", id)
	return protocol.JobStatus{}
}

func (r *pruneRig) hostBusy() bool {
	r.s.Actions.mu.Lock()
	defer r.s.Actions.mu.Unlock()
	return r.s.Actions.busy[string(KindHost)+"\x00host"] || r.s.Actions.inflight["pr"] != 0
}

func TestPruneNeedsPermission(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling"))
	r.add("reader", pruneScope(true, "dangling"), manifest.PermDockerRead)
	if _, err := r.s.Host.DockerPrune("reader", protocol.DockerPruneRequest{What: "dangling"}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	if _, whats := r.snapshot(); len(whats) != 0 {
		t.Fatalf("%v", whats)
	}
}

func TestPruneVerbMustBeGranted(t *testing.T) {
	r := newPruneRig(t, pruneScope(false, "dangling"))
	if _, err := r.prune("unused", r.ticket("unused")); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "outside this plugin's grant") {
		t.Fatalf("%v", err)
	}
	if _, err := r.prune("dangling", ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs an admin's click") {
		t.Fatalf("no ticket: %v", err)
	}
	if _, err := r.prune("dangling", r.ticket("build-cache")); !errors.Is(err, protocol.ErrTicket) {
		t.Fatalf("ticket for another verb: %v", err)
	}
	if _, whats := r.snapshot(); len(whats) != 0 {
		t.Fatalf("%v", whats)
	}
	res, err := r.prune("dangling", r.ticket("dangling"))
	if err != nil || res.Job == "" {
		t.Fatalf("%+v %v", res, err)
	}
	if st := r.wait(res.Job); st.State != protocol.JobOK {
		t.Fatalf("%+v", st)
	}
	if audit, whats := r.snapshot(); len(whats) != 1 || whats[0] != "dangling" || !hasLine(audit, "alice docker.prune dangling host: ok") {
		t.Fatalf("%v %v", whats, audit)
	}
}

func TestPruneUnknownWhatRefused(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling", "build-cache", "unused"))
	for _, what := range []string{"volumes", "system", "containers", "-a", "", "networks", "dangling ", "Dangling", "unused --filter until=1h"} {
		if _, err := r.prune(what, ""); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Errorf("%q: %v", what, err)
		}
	}
	if _, whats := r.snapshot(); len(whats) != 0 {
		t.Fatalf("seam called: %v", whats)
	}
}

func TestPruneReclaimedBytes(t *testing.T) {
	for _, c := range []struct {
		out  string
		want int64
	}{
		{"Deleted Images:\ndeleted: sha256:abc\n\nTotal reclaimed space: 1.2GB\n", 1_200_000_000},
		{"Total reclaimed space: 512B\n", 512},
		{"Total reclaimed space: 3.5kB", 3500},
		{"ID\tRECLAIMABLE\tSIZE\nabc\ttrue\t1MB\nTotal:\t2.5MB\n", 2_500_000},
		{"nothing to say\n", 0},
		{"Total reclaimed space: lots\n", 0},
		{"Total reclaimed space: -1GB\n", 0},
		{"Total reclaimed space: NaNGB\n", 0},
		{"Total reclaimed space: InfGB\n", 0},
		{"Total reclaimed space: 10000PB\n", 0},
		{"Total reclaimed space: 1.5TB\n", 1_500_000_000_000},
		{"Total reclaimed space: 2PB\n", 2_000_000_000_000_000},
		{"", 0},
	} {
		r := newPruneRig(t, pruneScope(true, "dangling"))
		r.fn = func(ctx context.Context, what string, out io.Writer) error {
			_, _ = io.WriteString(out, c.out)
			return nil
		}
		res, err := r.prune("dangling", "")
		if err != nil {
			t.Fatal(err)
		}
		st := r.wait(res.Job)
		var got protocol.PruneResult
		if st.State != protocol.JobOK || json.Unmarshal(st.Result, &got) != nil || got.ReclaimedBytes != c.want {
			t.Errorf("%q: %+v %s", c.out, st, st.Result)
		}
		if !strings.Contains(st.Output, strings.TrimSpace(c.out)) {
			t.Errorf("%q: output %q", c.out, st.Output)
		}
	}
}

func TestPruneOnePerHost(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling", "build-cache"))
	release := make(chan struct{})
	r.fn = func(ctx context.Context, what string, out io.Writer) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	res, err := r.prune("dangling", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.prune("build-cache", ""); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "already running on host") {
		t.Fatalf("%v", err)
	}
	close(release)
	r.wait(res.Job)
	res, err = r.prune("build-cache", "")
	if err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
	r.wait(res.Job)
}

func TestPruneEndRunsWhenJobStartFails(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling"))
	release := make(chan struct{})
	var seeds []string
	for i := range protocol.MaxJobsPerPlugin {
		id, err := r.s.Jobs.Start("pr", KindContainer, fmt.Sprintf("seed-%d", i), JobOpts{}, func(ctx context.Context, _ io.Writer) (any, error) {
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
	_, err := r.prune("dangling", "")
	if !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("%v", err)
	}
	audit, whats := r.snapshot()
	if !hasLine(audit, "docker.prune dangling host: allowed") || !hasLine(audit, "docker.prune dangling host: failed: "+protocol.ErrBusy.Error()+": target busy or job limit reached") {
		t.Fatalf("Jobs.Start not reached or End not run: %v", audit)
	}
	if len(whats) != 0 || r.hostBusy() {
		t.Fatalf("whats %v busy %v", whats, r.hostBusy())
	}
	close(release)
	for _, id := range seeds {
		r.wait(id)
	}
	res, err := r.prune("dangling", "")
	if err != nil {
		t.Fatalf("a later prune: %v", err)
	}
	r.wait(res.Job)
}

func TestPruneEndRunsWhenJobRunnerStopped(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "build-cache"))
	r.s.Jobs.StopAll()
	if _, err := r.prune("build-cache", ""); err == nil || !strings.Contains(err.Error(), "job runner stopped") {
		t.Fatalf("%v", err)
	}
	if audit, _ := r.snapshot(); !hasLine(audit, "docker.prune build-cache host: failed: job runner stopped") || r.hostBusy() {
		t.Fatalf("%v", audit)
	}
}

func TestPruneRunsWhenOwnUnknown(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling"))
	r.own = Own{Unknown: true}
	res, err := r.prune("dangling", "")
	if err != nil {
		t.Fatal(err)
	}
	if st := r.wait(res.Job); st.State != protocol.JobOK {
		t.Fatalf("%+v", st)
	}
}

func TestPruneJobTimeoutAndFailure(t *testing.T) {
	if pruneJobTimeout != 10*time.Minute {
		t.Fatalf("timeout %v", pruneJobTimeout)
	}
	r := newPruneRig(t, pruneScope(true, "unused"))
	r.fn = func(ctx context.Context, what string, out io.Writer) error {
		_, _ = io.WriteString(out, "partial\n")
		return errors.New(`Trinetra reaches Docker through sudo and the sudoers rule does not allow "docker image prune"; see trinetra doctor` + "\n" + strings.Repeat("x", 2048))
	}
	res, err := r.prune("unused", "")
	if err != nil {
		t.Fatal(err)
	}
	st := r.wait(res.Job)
	audit, whats := r.snapshot()
	if st.State != protocol.JobFailed || len(st.Result) != 0 || len(whats) != 1 || whats[0] != "unused" {
		t.Fatalf("%+v %v", st, whats)
	}
	if !hasLine(audit, `docker.prune unused host: failed: Trinetra reaches Docker through sudo and the sudoers rule does not allow "docker image prune"; see trinetra doctor (`) {
		t.Fatalf("%v", audit)
	}
}

func TestPruneDenyListHost(t *testing.T) {
	r := newPruneRig(t, pruneScope(true, "dangling"))
	r.s.Actions.d.Deny = func() []string { return []string{"host"} }
	if _, err := r.prune("dangling", ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "control_deny") {
		t.Fatalf("%v", err)
	}
	if _, whats := r.snapshot(); len(whats) != 0 {
		t.Fatalf("%v", whats)
	}
}
