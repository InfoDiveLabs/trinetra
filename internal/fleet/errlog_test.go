package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

var initSafegoOnce sync.Once

func withFleetJournal(t *testing.T) *errlog.Journal {
	t.Helper()
	initSafegoOnce.Do(func() {
		safego.Init(safego.Config{
			Report:   func(p safego.Panic) { errlog.For(p.Component).Panic(p.Value, p.Stack, p.Frame) },
			Policies: map[string]safego.Policy{"fleet:listener": safego.Stop, "fleet:test:stopped": safego.Stop},
			Sleep:    func(context.Context, time.Duration) bool { return true },
		})
	})
	j := errlog.Open(errlog.Options{Dir: t.TempDir()})
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	errlog.Setup(io.Discard, j)
	t.Cleanup(func() {
		j.Close()
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	return j
}

func TestMasterHandlerPanicRecorded(t *testing.T) {
	j := withFleetJournal(t)
	var n atomic.Int32
	f := newMasterFixture(t, func(mc *MasterConfig) {
		mc.OnSkew = func(string, time.Time, int64) {
			if n.Add(1) == 1 {
				panic("skew boom")
			}
		}
	})
	_, c := f.join(t, nil)
	post := func() int {
		b, _ := json.Marshal(LiveUpdate{SentAt: time.Now().Unix(), Version: "v9", Snapshot: json.RawMessage(`{"cpu":1}`)})
		resp, err := c.Post(f.srv.URL+PathLive, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(); got != http.StatusInternalServerError {
		t.Fatalf("panicking request status %d, want 500", got)
	}
	if got := post(); got != http.StatusOK {
		t.Fatalf("next request status %d, want 200", got)
	}
	j.Flush(2 * time.Second)
	var recs []errlog.Record
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { recs = append(recs, r); return true }); err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	if r := recs[0]; r.Component != "fleet:listener" || !strings.Contains(r.Msg, "skew boom") || r.Stack == "" {
		t.Fatalf("record = %+v", r)
	}
}

type funcHandler func(string, ...any)

func (funcHandler) Enabled(context.Context, slog.Level) bool { return true }

func (f funcHandler) Handle(_ context.Context, r slog.Record) error {
	f("%s", r.Message)
	return nil
}

func (f funcHandler) WithAttrs([]slog.Attr) slog.Handler { return f }

func (f funcHandler) WithGroup(string) slog.Handler { return f }

func funcLog(f func(string, ...any)) errlog.Logger {
	if f == nil {
		f = func(string, ...any) {}
	}
	return errlog.NewLogger(funcHandler(f), "test")
}

func TestRunLoopWaitSkipsStoppedLoop(t *testing.T) {
	withFleetJournal(t)
	ctx, cancel := context.WithCancel(context.Background())
	l := runLoop(ctx, "fleet:test:stopped", func(context.Context) { panic("loop boom") })
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(safego.Stopped(), "fleet:test:stopped") {
		if time.Now().After(deadline) {
			t.Fatal("component never stopped")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	waited := make(chan struct{})
	go func() { l.wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait blocked on a stopped loop")
	}
}

func TestRunLoopWaitsForRunningLoop(t *testing.T) {
	withFleetJournal(t)
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	entered := make(chan struct{})
	l := runLoop(ctx, "fleet:test:running", func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
		<-release
	})
	<-entered
	cancel()
	waited := make(chan struct{})
	go func() { l.wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("wait returned while the loop was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait did not return after the loop finished")
	}
}

func TestMasterPanicAfterWriteHeaderRecordedOnce(t *testing.T) {
	j := withFleetJournal(t)
	rec := httptest.NewRecorder()
	recovered(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		panic("mid-stream boom")
	})).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want the 200 already sent", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "internal error") {
		t.Fatalf("500 body written after the header: %q", rec.Body.String())
	}
	j.Flush(2 * time.Second)
	n := 0
	_ = errlog.Scan(j.Dir(), func(errlog.Record) bool { n++; return true })
	if n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
}
