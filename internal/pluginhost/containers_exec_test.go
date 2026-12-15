package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestDecoyNamedLikeTheIDNoLongerBlocks(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.core.mon.Containers = append(r.core.mon.Containers, core.MonitoringContainerView{Name: cid("web-1")})
	if _, err := r.do("start", "web-1", 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 1 || execs[0].id != cid("web-1") {
		t.Fatalf("%v", execs)
	}
	if v := r.verifies(); len(v) != 1 || v[0] != cid("web-1")+" web-1" {
		t.Fatalf("%v", v)
	}
}

func TestVerifyRunsImmediatelyBeforeExec(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.verifyFn = func(id, name string) error {
		return fmt.Errorf("container %s is now %s", id[:12], "/"+id)
	}
	if _, err := r.do("start", "web-1", 0, ""); err == nil || !strings.Contains(err.Error(), "is now") {
		t.Fatalf("%v", err)
	}
	res, err := r.do("stop", "web-2", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(res.Job); st.State != protocol.JobFailed {
		t.Fatalf("%+v", st)
	}
	audit, _, execs := r.snapshot()
	if len(execs) != 0 {
		t.Fatalf("ran after a failed verify: %v", execs)
	}
	if !hasLine(audit, "docker.control start web-1: failed: container") || !hasLine(audit, "docker.control stop web-2: failed: container") {
		t.Fatalf("%v", audit)
	}
	if r.busy("web-1") || r.busy("web-2") {
		t.Fatal("busy after failed verify")
	}
	r.verifyFn = nil
	r.s.Host.d.ContainerVerify = nil
	if _, err := r.do("start", "web-1", 0, ""); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("no verify seam must fail closed: %v", err)
	}
}

func TestTargetRefusalIsUniform(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "label"))
	r.canon["web-2"] = "web-3"
	cases := []string{"ghost", "unl", "web-2"}
	var texts []string
	for _, n := range cases {
		_, err := r.do("start", n, 0, "")
		if !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Fatalf("%s: %v", n, err)
		}
		texts = append(texts, strings.ReplaceAll(err.Error(), n, "NAME"))
	}
	for _, s := range texts {
		if s != texts[0] || !strings.Contains(s, "NAME is not a container this plugin may control") {
			t.Fatalf("refusals differ: %q", texts)
		}
	}
	audit, _, execs := r.snapshot()
	if len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
	var lines []string
	for _, n := range cases {
		for _, l := range audit {
			if strings.Contains(l, "docker.control start "+n+":") {
				lines = append(lines, strings.ReplaceAll(l, n, "NAME"))
			}
		}
	}
	if len(lines) != len(cases) {
		t.Fatalf("each refusal must be audited once: %v", audit)
	}
	for _, l := range lines {
		if l != lines[0] {
			t.Fatalf("audit lines differ: %q", lines)
		}
	}
	if _, err := r.do("start", "lab", 0, ""); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateRefusalIsUniform(t *testing.T) {
	r := newUpdRig(t, updScope(true, "shop", "gone", "renamed"))
	r.projects["renamed"] = ComposeProject{Name: "other"}
	r.details = append(r.details, ContainerDetail{ID: strings.Repeat("d", 64), Name: "renamed-1", Labels: map[string]string{"com.docker.compose.project": "renamed"}})
	var texts []string
	for _, n := range []string{"blog", "gone", "renamed"} {
		_, err := r.update(n, "")
		if !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Fatalf("%s: %v", n, err)
		}
		texts = append(texts, strings.ReplaceAll(err.Error(), n, "NAME"))
	}
	for _, s := range texts {
		if s != texts[0] || !strings.Contains(s, "NAME is not a Compose project this plugin may update") {
			t.Fatalf("refusals differ: %q", texts)
		}
	}
}

func TestPreBeginWorkIsRateLimited(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.canon["web-2"] = "web-3"
	for i := 0; i < protocol.ActionsPerMinute; i++ {
		if _, err := r.do("start", "web-2", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Fatalf("%d: %v", i, err)
		}
	}
	_, before, _ := r.snapshot()
	_, err := r.do("start", "web-2", 0, "")
	if !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	if _, after, _ := r.snapshot(); len(after) != len(before) {
		t.Fatal("docker work ran past the pre-Begin limit")
	}
	audit, _, _ := r.snapshot()
	if !hasLine(audit, "docker.control start web-2: refused: plugin: rate limit exceeded: at most 30 actions a minute") {
		t.Fatalf("%v", audit)
	}
}

func TestPreBeginLimitRefillsAndCountsTickets(t *testing.T) {
	e := newActEnv(t)
	c := e.call("ghost")
	c.Verb = "start"
	c.Ticket = e.mint(c)
	for i := 0; i < protocol.ActionsPerMinute; i++ {
		if err := e.a.Precheck(c); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if err := e.a.Precheck(c); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("a replayed unspent ticket must be limited: %v", err)
	}
	e.now = e.now.Add(time.Minute / protocol.ActionsPerMinute)
	if err := e.a.Precheck(c); err != nil {
		t.Fatalf("one token refills each minute/ActionsPerMinute: %v", err)
	}
	if err := e.a.Precheck(c); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	e.a.Forget("p")
	if err := e.a.Precheck(e.call("web")); err != nil && errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("Forget resets the bucket: %v", err)
	}
}

func TestInlineTimeoutTextFollowsDeadline(t *testing.T) {
	old := containerInlineDeadline
	t.Cleanup(func() { containerInlineDeadline = old })
	containerInlineDeadline = 3 * time.Second
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := deadlineErr(ctx, errors.New("signal: killed")); err == nil || err.Error() != "timed out after 3s" {
		t.Fatalf("%v", err)
	}
}

func TestControlJobTimeoutIsNamed(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	old := controlJobSlack
	controlJobSlack = 50*time.Millisecond - time.Second
	t.Cleanup(func() { controlJobSlack = old })
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		<-ctx.Done()
		return nil, errors.New("signal: terminated")
	}
	res, err := r.do("stop", "web-1", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	st := r.waitJob(res.Job)
	if st.State != protocol.JobTimeout || !strings.HasSuffix(st.Output, "timed out after 50ms") {
		t.Fatalf("%+v", st)
	}
	if audit, _, _ := r.snapshot(); !hasLine(audit, "docker.control stop web-1: failed: timed out after 50ms") {
		t.Fatalf("%v", audit)
	}
}

func TestPidModeComesFromInspect(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.own = Own{ContainerID: cid("self")}
	r.facts = func(f ContainerFacts) ContainerFacts { f.PidMode = "container:" + cid("self"); return f }
	if _, err := r.do("start", "web-1", 0, ""); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "process namespace") {
		t.Fatalf("%v", err)
	}
	if _, _, execs := r.snapshot(); len(execs) != 0 {
		t.Fatalf("%v", execs)
	}
}

func TestProtectedPidNamespace(t *testing.T) {
	self, host, other := cid("self"), cid("pidhost"), cid("other")
	own := Own{ContainerID: self, PIDHosts: [2]string{host, cid("netanchor")}}
	cases := []struct {
		f  ContainerFacts
		ok bool
	}{
		{factsOf(other), true},
		{func() ContainerFacts { f := factsOf(other); f.PidMode = "container:" + self; return f }(), false},
		{func() ContainerFacts { f := factsOf(other); f.PidMode = "host"; return f }(), true},
		{factsOf(host), false},
		{factsOf(cid("netanchor")), false},
		{func() ContainerFacts { f := factsOf(other); f.PidMode = "container:" + other; return f }(), true},
	}
	for i, c := range cases {
		reason, ok := Protected(KindContainer, "x", c.f, own, nil)
		if ok != c.ok {
			t.Errorf("%d: %v %q", i, ok, reason)
		}
	}
	if _, ok := Protected(KindContainer, "x", factsOf(host), Own{PIDHosts: [2]string{host}}, nil); ok {
		t.Error("the pid host is protected even when Trinetra's own container is not known by id")
	}
}

func TestTicketedAndUnattendedBucketsAreSeparate(t *testing.T) {
	e := newActEnv(t)
	e.scope["p"] = dockerScope(true, "all")
	u := e.call("web")
	for i := 0; i < protocol.ActionsPerMinute; i++ {
		_ = e.a.Precheck(u)
	}
	if err := e.a.Precheck(u); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	if err := e.a.Precheck(e.ticketed("web")); err != nil {
		t.Fatalf("an admin's click must not be starved by unattended calls: %v", err)
	}
}
