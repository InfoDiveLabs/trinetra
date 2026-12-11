package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func brokerRecs(m *memJournal) []errlog.Record {
	var out []errlog.Record
	for _, r := range m.all() {
		if strings.HasPrefix(r.Component, "broker:") {
			out = append(out, r)
		}
	}
	return out
}

func TestBrokerErrorLineOnExecFailure(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		code := 1
		ExecTraceOf(ctx).Set(ExecRecord{Argv: []string{"sudo", "-n", "docker", verb, "--", id}, ExitCode: &code, ElapsedMS: 12,
			Kills:  []KillAttempt{{AtMS: 8000, Signal: "SIGTERM", To: "pid 42", Errno: "EPERM"}},
			Stderr: "Error response from daemon: boom", Stdout: "partial"})
		return nil, errors.New("Error response from daemon: boom")
	}
	if _, err := r.do("start", "web-1", 0, ""); err == nil {
		t.Fatal("want error")
	}
	recs := brokerRecs(r.journal)
	if len(recs) != 1 {
		t.Fatalf("%v", recs)
	}
	rec := recs[0]
	if rec.Level != errlog.LevelError || rec.Component != "broker:docker.control" || rec.Msg != "docker.control start web-1 failed: exec, exit 1" ||
		rec.ErrID != errlog.ErrID("broker:docker.control", "start exec", "") {
		t.Fatalf("%+v", rec)
	}
	want := map[string]string{"plugin": "ctl", "verb": "start", "target": "web-1", "exit_code": "1", "timeout_ms": "8000", "elapsed_ms": "12",
		"stderr_tail": "Error response from daemon: boom", "stdout_tail": "partial", "kind": "exec", "argv": "sudo -n docker start -- [redacted]"}
	for k, v := range want {
		if rec.Fields[k] != v {
			t.Errorf("%s = %q, want %q", k, rec.Fields[k], v)
		}
	}
	if !strings.Contains(rec.Fields["kill_attempts"], `"errno":"EPERM"`) {
		t.Errorf("kills %s", rec.Fields["kill_attempts"])
	}
	for _, k := range []string{"signal", "linger_ms", "still_running"} {
		if _, ok := rec.Fields[k]; ok {
			t.Errorf("empty %s kept", k)
		}
	}
}

func TestBrokerErrorKinds(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.resolveE = SudoRefusal("Trinetra reaches Docker through sudo and the sudoers rule does not allow \"docker inspect\"; see trinetra doctor")
	if _, err := r.do("start", "web-1", 0, ""); err == nil {
		t.Fatal("want error")
	}
	r.resolveE = nil
	old := controlJobSlack
	controlJobSlack = 20*time.Millisecond - time.Second
	t.Cleanup(func() { controlJobSlack = old })
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		<-ctx.Done()
		return nil, errors.New("signal: terminated")
	}
	res, err := r.do("stop", "web-2", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	r.waitJob(res.Job)
	recs := brokerRecs(r.journal)
	if len(recs) != 2 || recs[0].Fields["kind"] != "sudo" || recs[0].Fields["verb"] != "start" || recs[1].Fields["kind"] != "timeout" || recs[1].Fields["timeout_ms"] != "20" {
		t.Fatalf("%v", recs)
	}
}

func TestBrokerErrorOnComposeCheckRefusal(t *testing.T) {
	r := newUpdRig(t, updScope(true, "shop"))
	r.checkFn = func(ComposeProject) error { return errors.New("compose file /srv/shop/compose.yaml uses include") }
	if _, err := r.update("shop", ""); err == nil {
		t.Fatal("want refusal")
	}
	recs := brokerRecs(r.journal)
	if len(recs) != 1 || recs[0].Fields["kind"] != "compose-check" || recs[0].Component != "broker:docker.update" || recs[0].Fields["target"] != "shop" ||
		recs[0].Msg != "docker.update update shop failed: compose-check" || !strings.Contains(recs[0].Fields["stderr_tail"], "uses include") {
		t.Fatalf("%v", recs)
	}
	if k := failKind(context.Background(), fmt.Errorf("wrapped: %w", markedCheck{})); k != "compose-check" {
		t.Fatalf("a ComposeCheckFailed error from any seam is a compose-check failure: %s", k)
	}
}

type markedCheck struct{}

func (markedCheck) Error() string       { return "compose file /x uses include" }
func (markedCheck) ComposeCheckFailed() {}

func TestBrokerErrorStillRunningIsNamed(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		ExecTraceOf(ctx).Set(ExecRecord{Argv: []string{"sudo", "-n", "docker", verb}, StillRunning: true, LingerMS: 30000})
		return nil, errors.New("signal: killed")
	}
	_, err := r.do("start", "web-1", 0, "")
	if err == nil || !strings.Contains(err.Error(), "the Docker command was still running when Trinetra stopped waiting") {
		t.Fatalf("%v", err)
	}
	logs := r.logs()
	if len(logs) != 1 || logs[0].Level != "INFO" || !strings.Contains(logs[0].Msg, "still running") || !strings.Contains(logs[0].Msg, "docker.control start web-1") {
		t.Fatalf("%+v", logs)
	}
}

func TestForgetIsCancelledNotTimeout(t *testing.T) {
	j := NewJobs(time.Now, func(string, string, any) {})
	got := make(chan string, 1)
	if _, err := j.Start("p", KindHost, "host", JobOpts{Timeout: time.Hour}, func(ctx context.Context, _ io.Writer) (any, error) {
		<-ctx.Done()
		k := failKind(ctx, errors.New("signal: terminated"))
		got <- k
		return nil, ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	j.Forget("p")
	if k := <-got; k != "cancelled" {
		t.Fatal(k)
	}
}

func timedOutStop(t *testing.T) (context.Context, *ExecTrace) {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	t.Cleanup(cancel)
	ctx, tr := WithExecTrace(ctx)
	code := 137
	tr.Set(ExecRecord{Argv: []string{"sudo", "-n", "docker", "stop", "--time", "10", "--", "abc"}, ExitCode: &code, Signal: "SIGKILL", ElapsedMS: 20000,
		Kills:  []KillAttempt{{AtMS: 18000, Signal: "SIGTERM", To: "pgid 9"}, {AtMS: 19000, Signal: "SIGKILL", To: "pgid 9", Errno: "ESRCH"}},
		Stderr: "stopping abc\npassword=hunter2hunter2", Stdout: "abc"})
	return ctx, tr
}

func TestBrokerFailWritesJournalRecord(t *testing.T) {
	m := &memJournal{}
	h := &Host{d: HostDeps{Errors: m}}
	ctx, tr := timedOutStop(t)
	c := Call{Plugin: "ctl", Perm: manifest.PermDockerControl, Verb: "stop", Target: "web-1"}
	shown := errors.New("stop web-1 timed out")
	if err := h.brokerFail(ctx, c, 20*time.Second, errors.New("signal: killed"), shown, tr); err != shown {
		t.Fatalf("shown error changed: %v", err)
	}
	recs := m.all()
	if len(recs) != 1 {
		t.Fatalf("%v", recs)
	}
	r := recs[0]
	if r.Level != errlog.LevelError || r.Component != "broker:docker.control" || r.Msg != "docker.control stop web-1 failed: timeout, exit 137, signal SIGKILL" ||
		r.ErrID != errlog.ErrID("broker:docker.control", "stop timeout", "") {
		t.Fatalf("%+v", r)
	}
	want := map[string]string{"plugin": "ctl", "verb": "stop", "target": "web-1", "kind": "timeout", "timeout_ms": "20000",
		"argv": "sudo -n docker stop --time 10 -- abc", "exit_code": "137", "signal": "SIGKILL", "elapsed_ms": "20000", "stdout_tail": "abc"}
	for k, v := range want {
		if r.Fields[k] != v {
			t.Errorf("%s = %q, want %q", k, r.Fields[k], v)
		}
	}
	if !strings.HasPrefix(r.Fields["stderr_tail"], "stopping abc\n") || strings.Contains(r.Fields["stderr_tail"], "hunter2") {
		t.Errorf("stderr_tail %q", r.Fields["stderr_tail"])
	}
	var kills []KillAttempt
	if err := json.Unmarshal([]byte(r.Fields["kill_attempts"]), &kills); err != nil || len(kills) != 2 || kills[1].Errno != "ESRCH" {
		t.Errorf("kill_attempts %q %v", r.Fields["kill_attempts"], err)
	}
	for _, k := range []string{"linger_ms", "still_running"} {
		if _, ok := r.Fields[k]; ok {
			t.Errorf("empty %s kept", k)
		}
	}
	for _, s := range []string{r.Msg, r.Fields["plugin"], r.Fields["target"]} {
		if strings.Contains(s, "docker stop") || strings.Contains(s, "stopping abc") {
			t.Errorf("argv or output outside its keys: %q", s)
		}
	}
}

func TestBrokerFailSameVerbAndKindShareErrID(t *testing.T) {
	m := &memJournal{}
	h := &Host{d: HostDeps{Errors: m}}
	for _, target := range []string{"web-1", "db"} {
		ctx, tr := timedOutStop(t)
		c := Call{Plugin: "ctl", Perm: manifest.PermDockerControl, Verb: "stop", Target: target}
		_ = h.brokerFail(ctx, c, time.Second, errors.New("signal: killed"), fmt.Errorf("stop %s timed out", target), tr)
	}
	recs := m.all()
	if len(recs) != 2 || recs[0].ErrID != recs[1].ErrID || recs[0].Fields["target"] == recs[1].Fields["target"] {
		t.Fatalf("%v", recs)
	}
}

func TestBrokerFailNeverBlocks(t *testing.T) {
	hold := make(chan struct{})
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Queue: 2, Stderr: io.Discard, OnWrite: func(errlog.Record) { <-hold }})
	t.Cleanup(j.Close)
	t.Cleanup(func() { close(hold) })
	h := &Host{d: HostDeps{Errors: errlogJournal{j}}}
	c := Call{Plugin: "ctl", Perm: manifest.PermDockerControl, Verb: "start", Target: "web-1"}
	for i := 0; i < 50; i++ {
		start := time.Now()
		_ = h.brokerFail(context.Background(), c, 0, errors.New("boom"), nil, nil)
		if d := time.Since(start); d > 10*time.Millisecond {
			t.Fatalf("brokerFail %d blocked %v", i, d)
		}
	}
	var nilHost = &Host{}
	_ = nilHost.brokerFail(context.Background(), c, 0, errors.New("boom"), nil, nil)
}

type errlogJournal struct{ *errlog.Journal }

func (errlogJournal) Groups(errlog.Query) ([]errlog.Group, error) { return nil, nil }

func (errlogJournal) Get(string) (errlog.Detail, bool, error) { return errlog.Detail{}, false, nil }

func TestBrokerFailMsgCarriesNoDockerOutput(t *testing.T) {
	m := &memJournal{}
	h := &Host{d: HostDeps{Errors: m}}
	c := Call{Plugin: "ctl", Perm: manifest.PermDockerControl, Verb: "start", Target: "web-1"}
	shown := errors.New("Error response from daemon: mount /srv/private/data denied")
	if err := h.brokerFail(context.Background(), c, 0, shown, shown, nil); err != shown {
		t.Fatalf("shown error changed: %v", err)
	}
	r := m.all()[0]
	if r.Msg != "docker.control start web-1 failed: exec" || strings.Contains(r.Msg, "/srv/private") {
		t.Fatalf("msg %q", r.Msg)
	}
	if r.Fields["stderr_tail"] != shown.Error() {
		t.Fatalf("stderr_tail %q", r.Fields["stderr_tail"])
	}
	p := errlog.ForPlugin(r)
	for k, v := range p.Fields {
		if strings.Contains(v, "/srv/private") {
			t.Fatalf("errors.read sees %s=%q", k, v)
		}
	}
	if strings.Contains(p.Msg, "/srv/private") {
		t.Fatalf("errors.read msg %q", p.Msg)
	}
}
