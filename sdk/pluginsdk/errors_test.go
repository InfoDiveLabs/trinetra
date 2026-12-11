package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func hangingHost(t *testing.T) (*Plugin, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	conns := make(chan net.Conn, 256)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			conns <- c
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		for {
			select {
			case c := <-conns:
				c.Close()
			default:
				return
			}
		}
	})
	p := New(Options{})
	p.host = &hostConn{path: ln.Addr().String(), token: "t"}
	return p, &accepted
}

func renderPanic(p *Plugin) error {
	p.HandleSlot("s", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) { panic("boom") })
	raw, _ := json.Marshal(protocol.SlotRequest{SlotID: "s"})
	_, err := p.dispatch(context.Background(), protocol.Request{Method: protocol.CallRenderSlot, Params: raw})
	return err
}

func TestReportErrorNilIsNoop(t *testing.T) {
	p, accepted := hangingHost(t)
	p.ReportError(nil, map[string]string{"a": "b"})
	time.Sleep(200 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Fatalf("nil error opened %d connections", n)
	}
}

func TestReportErrorNotConnectedIsNoop(t *testing.T) {
	p := New(Options{})
	p.ReportError(errors.New("x"), nil)
}

func TestReportErrorDoesNotBlockWhenHostHangs(t *testing.T) {
	p, accepted := hangingHost(t)
	start := time.Now()
	p.ReportError(errors.New("x"), nil)
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("ReportError blocked for %v", d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for accepted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if accepted.Load() != 1 {
		t.Fatal("report was not sent")
	}
	deadline = time.Now().Add(4 * time.Second)
	for len(p.reports) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(p.reports) != 0 {
		t.Fatal("report send outlived its 2 s deadline")
	}
}

func TestReportsBoundedInFlight(t *testing.T) {
	p, accepted := hangingHost(t)
	start := time.Now()
	for range 100 {
		if err := renderPanic(p); err == nil || err.Error() != "plugin handler panic: boom" {
			t.Fatalf("%v", err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("100 panics took %v", d)
	}
	time.Sleep(300 * time.Millisecond)
	if n := accepted.Load(); n > maxReportsInFlight || n == 0 {
		t.Fatalf("%d connections to the host, want 1 to %d", n, maxReportsInFlight)
	}
}

func TestCutStack(t *testing.T) {
	long := make([]byte, protocol.MaxErrorStack+100)
	for i := range long {
		long[i] = 'a'
	}
	if got := cutStack(long); len(got) != protocol.MaxErrorStack {
		t.Fatalf("len %d", len(got))
	}
	multi := append(long[:protocol.MaxErrorStack-1:protocol.MaxErrorStack-1], "é"...)
	if got := cutStack(append(multi, 'x')); len(got) != protocol.MaxErrorStack-1 || !utf8.ValidString(got) {
		t.Fatalf("cut a rune: len %d", len(got))
	}
	if got := cutStack([]byte("short")); got != "short" {
		t.Fatal(got)
	}
}

func TestLinkBuilder(t *testing.T) {
	w := Link("t", "x", protocol.Link{Label: "a", URL: "https://github.com/"})
	if w.Kind != "link" || w.Title != "t" || w.Link == nil || w.Link.Text != "x" ||
		len(w.Link.Links) != 1 || w.Link.Links[0].URL != "https://github.com/" {
		t.Fatalf("%+v", w)
	}
}

func TestReportsRateLimited(t *testing.T) {
	p := New(Options{})
	now := time.Unix(1000, 0)
	p.reportClock = func() time.Time { return now }
	for i := range protocol.ErrorReportsPerMinute {
		var r protocol.ErrorReport
		if !p.admitReport(&r) || r.Fields != nil {
			t.Fatalf("report %d: %+v", i, r)
		}
	}
	for range 5 {
		if p.admitReport(&protocol.ErrorReport{}) {
			t.Fatal("report past the per-minute cap admitted")
		}
	}
	p.dropReport()
	now = now.Add(59 * time.Second)
	if p.admitReport(&protocol.ErrorReport{}) {
		t.Fatal("cap reset before a minute")
	}
	now = now.Add(time.Second)
	r := protocol.ErrorReport{Fields: map[string]string{"a": "b"}}
	if !p.admitReport(&r) || r.Fields["reports_dropped"] != "7" || r.Fields["a"] != "b" {
		t.Fatalf("%+v", r)
	}
	r = protocol.ErrorReport{}
	if !p.admitReport(&r) || r.Fields != nil {
		t.Fatalf("dropped count sent twice: %+v", r)
	}
}

type nilErr struct{ msg string }

func (e *nilErr) Error() string { return e.msg }

func TestReportErrorTypedNilDoesNotPanic(t *testing.T) {
	p, accepted := hangingHost(t)
	var e *nilErr
	p.ReportError(e, nil)
	deadline := time.Now().Add(2 * time.Second)
	for accepted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if accepted.Load() != 1 {
		t.Fatal("typed-nil error was not reported")
	}
}

func TestErrorMessageOfTypedNil(t *testing.T) {
	var e *nilErr
	if got := errorMessage(e); got != "*pluginsdk.nilErr: Error panicked" {
		t.Fatal(got)
	}
	if got := errorMessage(&nilErr{"x"}); got != "x" {
		t.Fatal(got)
	}
}

func TestOneShotHandshakeDeadlineIsContextError(t *testing.T) {
	p, _ := hangingHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := p.host.oneShot(ctx, protocol.MethodLog, struct{}{}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
}
