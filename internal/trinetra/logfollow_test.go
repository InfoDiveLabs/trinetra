package trinetra

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pipeSource struct {
	mu     sync.Mutex
	argv   []string
	pw     *io.PipeWriter
	closed atomic.Bool
}

type pipeRC struct {
	*io.PipeReader
	src *pipeSource
}

func (r pipeRC) Close() error {
	r.src.closed.Store(true)
	return r.PipeReader.Close()
}

func (s *pipeSource) Start(ctx context.Context, name string, args ...string) (io.ReadCloser, error) {
	pr, pw := io.Pipe()
	s.mu.Lock()
	s.argv = append([]string{name}, args...)
	s.pw = pw
	s.mu.Unlock()
	return pipeRC{pr, s}, nil
}

func (s *pipeSource) writer() *io.PipeWriter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pw
}

func (s *pipeSource) args() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.argv, " ")
}

func followFixture() (Exec, FileSource) {
	fs := fakeFS{files: map[string]string{"/var/run/docker.sock": ""}}
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "ps" {
			return []byte("web\trunning\tUp\n"), nil
		}
		return nil, nil
	}}
	return x, fs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestFollowLogsStreamsLinesAndArgv(t *testing.T) {
	x, fs := followFixture()
	src := &pipeSource{}
	f := newLogFollower(src, 4, 16, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := f.follow(ctx, x, fs, "web", 50)
	if err != nil {
		t.Fatal(err)
	}
	go fmt.Fprint(src.writer(), "one\ntwo\n")
	for _, want := range []string{"one", "two"} {
		select {
		case l := <-ch:
			if l.Text != want {
				t.Errorf("line = %q, want %q", l.Text, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no line %q", want)
		}
	}
	want := "docker logs --follow --timestamps --tail 50 web"
	if got := src.args(); got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestFollowLogsSudoAccess(t *testing.T) {
	fs := fakeFS{files: map[string]string{}}
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name == "sudo" && len(args) > 1 && args[1] == "ps" {
			return []byte("web\trunning\tUp\n"), nil
		}
		return nil, io.EOF
	}}
	src := &pipeSource{}
	f := newLogFollower(src, 4, 16, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := f.follow(ctx, x, fs, "web", 10); err != nil {
		t.Fatal(err)
	}
	want := "sudo docker logs --follow --timestamps --tail 10 web"
	if got := src.args(); got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestFollowLogsRejects(t *testing.T) {
	x, fs := followFixture()
	f := newLogFollower(&pipeSource{}, 4, 16, time.Minute)
	for _, name := range []string{"--since", "nope", ""} {
		if _, err := f.follow(context.Background(), x, fs, name, 10); err == nil {
			t.Errorf("follow(%q) = nil error", name)
		}
	}
	nox := fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, io.EOF }}
	if _, err := f.follow(context.Background(), nox, fakeFS{}, "web", 10); err == nil {
		t.Error("follow without docker = nil error")
	}
	if len(f.slots) != 0 {
		t.Errorf("rejected follows leaked %d slots", len(f.slots))
	}
}

func TestFollowLogsCancelClosesSourceAndChannel(t *testing.T) {
	x, fs := followFixture()
	src := &pipeSource{}
	f := newLogFollower(src, 4, 16, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := f.follow(ctx, x, fs, "web", 10)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFor(t, "source closed", src.closed.Load)
	select {
	case _, ok := <-ch:
		if ok {
			t.Error("got a line after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel not closed after cancel")
	}
	waitFor(t, "slot released", func() bool { return len(f.slots) == 0 })
}

func TestFollowLogsBackpressureDropsNeverBlocks(t *testing.T) {
	x, fs := followFixture()
	src := &pipeSource{}
	f := newLogFollower(src, 4, 4, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := f.follow(ctx, x, fs, "web", 10)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := src.writer()
		for i := 0; i < 1000; i++ {
			fmt.Fprintf(w, "line %d\n", i)
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("producer blocked by a stalled consumer")
	}
	if n := len(ch); n > 4 {
		t.Errorf("buffered %d lines, want at most 4", n)
	}
	go fmt.Fprint(src.writer(), "after\n")
	total, sawDrop := 0, false
	deadline := time.After(3 * time.Second)
	for last := false; !last; {
		select {
		case l := <-ch:
			total += 1 + l.Dropped
			sawDrop = sawDrop || l.Dropped > 0
			last = l.Text == "after"
		case <-deadline:
			t.Fatal("never saw the post-drain line")
		}
	}
	if !sawDrop || total != 1001 {
		t.Errorf("delivered+dropped = %d (drop seen %v), want 1001 with a drop count", total, sawDrop)
	}
}

func TestFollowLogsConcurrencyCap(t *testing.T) {
	x, fs := followFixture()
	f := newLogFollower(&pipeSource{}, 2, 16, time.Minute)
	var cancels []context.CancelFunc
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		if _, err := f.follow(ctx, x, fs, "web", 10); err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
	}
	if _, err := f.follow(context.Background(), x, fs, "web", 10); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("third stream err = %v, want too many", err)
	}
	cancels[0]()
	ctx4, cancel4 := context.WithCancel(context.Background())
	cancels = append(cancels, cancel4)
	waitFor(t, "slot freed", func() bool {
		_, err := f.follow(ctx4, x, fs, "web", 10)
		return err == nil
	})
	for _, c := range cancels {
		c()
	}
}

func TestFollowLogsIdleTimeoutEndsStream(t *testing.T) {
	x, fs := followFixture()
	src := &pipeSource{}
	f := newLogFollower(src, 4, 16, 80*time.Millisecond)
	ch, err := f.follow(context.Background(), x, fs, "web", 10)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Error("unexpected line")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle stream never ended")
	}
	if !src.closed.Load() {
		t.Error("source not closed on idle")
	}
}

func TestOSFollowKillsProcessGroupOnClose(t *testing.T) {
	pidFile := t.TempDir() + "/pid"
	rc, err := osFollow{}.Start(context.Background(), "sh", "-c", "sleep 300 & echo $! > "+pidFile+"; echo started; wait")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err := rc.Read(buf); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err := exec.Command("kill", "-0", strconv.Itoa(pid)).Run(); err != nil {
		t.Fatalf("grandchild %d not alive before close: %v", pid, err)
	}
	_ = rc.Close()
	waitFor(t, "grandchild killed", func() bool {
		return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() != nil
	})
}
