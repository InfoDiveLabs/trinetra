package pluginhost

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type jobEnv struct {
	j      *Jobs
	mu     sync.Mutex
	now    time.Time
	events []string
}

func newJobEnv() *jobEnv {
	e := &jobEnv{now: time.Unix(1000, 0)}
	e.j = NewJobs(func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now },
		func(id, kind string, payload any) {
			e.mu.Lock()
			e.events = append(e.events, id+" "+kind)
			e.mu.Unlock()
		})
	return e
}

func (e *jobEnv) advance(d time.Duration) { e.mu.Lock(); e.now = e.now.Add(d); e.mu.Unlock() }

func waitState(t *testing.T, j *Jobs, p, id, want string) protocol.JobStatus {
	t.Helper()
	var st protocol.JobStatus
	for i := 0; i < 400; i++ {
		var err error
		if st, err = j.Status(p, id); err != nil {
			t.Fatal(err)
		}
		if st.State == want {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state %q, want %q", st.State, want)
	return st
}

func block(release chan struct{}) JobFunc {
	return func(ctx context.Context, out io.Writer) (any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return nil, nil
		}
	}
}

func TestJobRunsAndReports(t *testing.T) {
	e := newJobEnv()
	release := make(chan struct{})
	done := make(chan error, 2)
	id, err := e.j.Start("p", KindHost, "h", JobOpts{Done: func(err error) { done <- err }},
		func(ctx context.Context, out io.Writer) (any, error) {
			<-release
			io.WriteString(out, "hi")
			return map[string]int{"n": 3}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := e.j.Status("p", id); st.State != protocol.JobRunning {
		t.Fatalf("state %q", st.State)
	}
	close(release)
	st := waitState(t, e.j, "p", id, protocol.JobOK)
	if string(st.Result) != `{"n":3}` || st.Output != "hi" || st.Ended == 0 || st.Started == 0 {
		t.Fatalf("%+v", st)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("Done called twice")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestJobTailOption(t *testing.T) {
	for _, tail := range []int{64 << 10, 1 << 20} {
		e := newJobEnv()
		id, _ := e.j.Start("p", KindHost, "h", JobOpts{Tail: tail}, func(ctx context.Context, out io.Writer) (any, error) {
			io.WriteString(out, strings.Repeat("a", 200<<10))
			return nil, nil
		})
		if st := waitState(t, e.j, "p", id, protocol.JobOK); len(st.Output) != 64<<10 {
			t.Fatalf("tail %d kept %d", tail, len(st.Output))
		}
	}
}

func TestDetachedJobSurvivesStopAll(t *testing.T) {
	e := newJobEnv()
	release := make(chan struct{})
	cancelled := make(chan bool, 1)
	id, err := e.j.Start("p", KindHost, "h", JobOpts{Detached: true, Timeout: 30 * time.Millisecond},
		func(ctx context.Context, out io.Writer) (any, error) {
			<-release
			cancelled <- ctx.Err() != nil
			return nil, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	e.j.StopAll()
	waitState(t, e.j, "p", id, protocol.JobTimeout)
	close(release)
	if <-cancelled {
		t.Fatal("detached job was cancelled")
	}
	time.Sleep(20 * time.Millisecond)
	if st, _ := e.j.Status("p", id); st.State != protocol.JobTimeout || st.Ended == 0 {
		t.Fatalf("%+v", st)
	}
}

func TestJobFailureKeepsExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	e := newJobEnv()
	errs := make(chan error, 1)
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{Done: func(err error) { errs <- err }}, func(ctx context.Context, out io.Writer) (any, error) {
		return nil, exec.CommandContext(ctx, "sh", "-c", "exit 7").Run()
	})
	st := waitState(t, e.j, "p", id, protocol.JobFailed)
	if st.ExitCode != 7 {
		t.Fatalf("exit %d", st.ExitCode)
	}
	if err := <-errs; err == nil {
		t.Fatal("Done got nil")
	}
}

func TestJobTimeout(t *testing.T) {
	e := newJobEnv()
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{Timeout: 20 * time.Millisecond}, block(make(chan struct{})))
	waitState(t, e.j, "p", id, protocol.JobTimeout)
}

func TestJobOutputTail(t *testing.T) {
	e := newJobEnv()
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{}, func(ctx context.Context, out io.Writer) (any, error) {
		for i := 0; i < 1<<20/4; i++ {
			io.WriteString(out, "é€")
		}
		return nil, nil
	})
	st := waitState(t, e.j, "p", id, protocol.JobOK)
	if len(st.Output) > protocol.JobOutputTail || len(st.Output) < protocol.JobOutputTail-4 || !utf8.ValidString(st.Output) {
		t.Fatalf("len %d valid %v", len(st.Output), utf8.ValidString(st.Output))
	}
}

func TestOneJobPerTarget(t *testing.T) {
	e := newJobEnv()
	rel := make(chan struct{})
	defer close(rel)
	if _, err := e.j.Start("p", KindUnit, "a", JobOpts{}, block(rel)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.j.Start("p", KindUnit, "a", JobOpts{}, block(rel)); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	if _, err := e.j.Start("p", KindContainer, "a", JobOpts{}, block(rel)); err != nil {
		t.Fatal(err)
	}
}

func TestFourJobsPerPlugin(t *testing.T) {
	e := newJobEnv()
	rel := make(chan struct{})
	defer close(rel)
	for i := 0; i < protocol.MaxJobsPerPlugin; i++ {
		if _, err := e.j.Start("p", KindHost, string(rune('a'+i)), JobOpts{}, block(rel)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.j.Start("p", KindHost, "z", JobOpts{}, block(rel)); !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	if _, err := e.j.Start("q", KindHost, "z", JobOpts{}, block(rel)); err != nil {
		t.Fatal(err)
	}
}

func TestStatusIsPerPlugin(t *testing.T) {
	e := newJobEnv()
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{}, func(context.Context, io.Writer) (any, error) { return nil, nil })
	if _, err := e.j.Status("q", id); !errors.Is(err, ErrUnknownJob) || err.Error() != "unknown job" {
		t.Fatalf("got %v", err)
	}
	if _, err := e.j.Status("p", "nope"); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("got %v", err)
	}
}

func TestFinishedJobsArePruned(t *testing.T) {
	e := newJobEnv()
	quick := func(context.Context, io.Writer) (any, error) { return nil, nil }
	old, _ := e.j.Start("p", KindHost, "old", JobOpts{}, quick)
	waitState(t, e.j, "p", old, protocol.JobOK)
	e.advance(protocol.JobKeep + time.Second)
	if _, err := e.j.Status("p", old); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("after an hour: %v", err)
	}
	var ids []string
	for i := 0; i < protocol.MaxKeptJobs+5; i++ {
		id, err := e.j.Start("p", KindHost, "t", JobOpts{}, quick)
		if err != nil {
			t.Fatal(err)
		}
		waitState(t, e.j, "p", id, protocol.JobOK)
		e.advance(time.Second)
		ids = append(ids, id)
	}
	if _, err := e.j.Status("p", ids[0]); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("oldest kept: %v", err)
	}
	if _, err := e.j.Status("p", ids[len(ids)-1]); err != nil {
		t.Fatal(err)
	}
	e.j.mu.Lock()
	n := len(e.j.jobs)
	e.j.mu.Unlock()
	if n > protocol.MaxKeptJobs {
		t.Fatalf("%d kept", n)
	}
}

func TestStopAllCancels(t *testing.T) {
	e := newJobEnv()
	before := runtime.NumGoroutine()
	rel := make(chan struct{})
	defer close(rel)
	var ids []string
	for _, n := range []string{"a", "b"} {
		id, _ := e.j.Start("p", KindHost, n, JobOpts{Timeout: time.Hour}, block(rel))
		ids = append(ids, id)
	}
	e.j.StopAll()
	for _, id := range ids {
		if st, _ := e.j.Status("p", id); st.State == protocol.JobRunning {
			t.Fatal("still running")
		}
	}
	for i := 0; i < 100 && runtime.NumGoroutine() > before; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestJobDoneEvent(t *testing.T) {
	e := newJobEnv()
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{}, func(context.Context, io.Writer) (any, error) { return nil, nil })
	waitState(t, e.j, "p", id, protocol.JobOK)
	for i := 0; i < 100; i++ {
		e.mu.Lock()
		n := len(e.events)
		e.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.events) != 1 || e.events[0] != "p "+protocol.EventJobDone {
		t.Fatalf("%v", e.events)
	}
}

func TestJobPanicRecorded(t *testing.T) {
	_, records := withJournal(t)
	e := newJobEnv()
	calls := make(chan error, 3)
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{Done: func(err error) { calls <- err }}, func(context.Context, io.Writer) (any, error) {
		panic("boom")
	})
	waitState(t, e.j, "p", id, protocol.JobFailed)
	if err := <-calls; err == nil {
		t.Fatal("Done got nil")
	}
	time.Sleep(20 * time.Millisecond)
	if len(calls) != 0 {
		t.Fatal("Done called twice")
	}
	if _, err := e.j.Start("p", KindHost, "h", JobOpts{}, func(context.Context, io.Writer) (any, error) { return nil, nil }); err != nil {
		t.Fatalf("target still busy: %v", err)
	}
	var got []errlog.Record
	for _, r := range records() {
		if r.Component == "plugins" && r.Stack != "" && strings.Contains(r.Msg, "boom") {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("job panic records = %+v", records())
	}
}

func TestForgetCancelsAndDrops(t *testing.T) {
	e := newJobEnv()
	cancelled := make(chan struct{})
	run, _ := e.j.Start("p", KindHost, "a", JobOpts{}, func(ctx context.Context, out io.Writer) (any, error) {
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	})
	fin, _ := e.j.Start("p", KindHost, "b", JobOpts{}, func(context.Context, io.Writer) (any, error) { return nil, nil })
	waitState(t, e.j, "p", fin, protocol.JobOK)
	e.j.Forget("p")
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("running job not cancelled")
	}
	if _, err := e.j.Status("p", fin); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("finished job kept: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	e.mu.Lock()
	n := len(e.events)
	e.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d events, want only the pre-Forget one (%s)", n, run)
	}
}

func TestDetachedTimeoutPassesError(t *testing.T) {
	e := newJobEnv()
	rel := make(chan struct{})
	got := make(chan error, 1)
	id, _ := e.j.Start("p", KindHost, "h", JobOpts{Detached: true, Timeout: 20 * time.Millisecond, Done: func(err error) { got <- err }},
		func(context.Context, io.Writer) (any, error) { <-rel; return nil, nil })
	waitState(t, e.j, "p", id, protocol.JobTimeout)
	close(rel)
	if err := <-got; err == nil {
		t.Fatal("Done(nil) after timeout")
	}
}

func TestStartRefusedAfterStopAll(t *testing.T) {
	e := newJobEnv()
	e.j.StopAll()
	if _, err := e.j.Start("p", KindHost, "h", JobOpts{}, func(context.Context, io.Writer) (any, error) { return nil, nil }); err == nil {
		t.Fatal("started after StopAll")
	}
}
