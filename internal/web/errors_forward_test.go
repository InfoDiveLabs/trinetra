package web

import (
	"bytes"
	"errors"
	"log"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type reportSink struct {
	mu   sync.Mutex
	recs []core.ErrorRecord
	n    int
	err  error
}

func (s *reportSink) report(recs []core.ErrorRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	if s.err != nil {
		return s.err
	}
	s.recs = append(s.recs, recs...)
	return nil
}

func (s *reportSink) snapshot() ([]core.ErrorRecord, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]core.ErrorRecord(nil), s.recs...), s.n
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func withForwardDefault(t *testing.T, report func([]core.ErrorRecord) error) (*lockedBuf, *Forwarder) {
	t.Helper()
	buf := &lockedBuf{}
	fwd := newForwarder(report, errlog.For("web"), time.Now, 10*time.Millisecond)
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	errlog.Install(NewForwardHandler(buf, fwd))
	t.Cleanup(func() {
		fwd.Close()
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	return buf, fwd
}

func TestForwarderNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	sink := &reportSink{}
	f := newForwarder(func(recs []core.ErrorRecord) error {
		<-release
		return sink.report(recs)
	}, errlog.For("web"), time.Now, 10*time.Millisecond)
	defer f.Close()
	start := time.Now()
	for range 10000 {
		f.Write(errlog.Record{Level: errlog.LevelWarn, Component: "web", Msg: "m"})
	}
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Fatalf("10000 writes took %v", el)
	}
	close(release)
	var delivered, dropped int
	waitFor(t, "dropped count", func() bool {
		recs, _ := sink.snapshot()
		delivered, dropped = 0, 0
		for _, r := range recs {
			if r.Msg == "m" {
				delivered++
			} else if strings.Contains(r.Msg, "not forwarded") {
				n, _ := strconv.Atoi(r.Fields["dropped"])
				dropped += n
			}
		}
		return delivered+dropped == 10000
	})
	if dropped == 0 || delivered > forwardQueue+2*forwardBatch {
		t.Fatalf("delivered %d dropped %d", delivered, dropped)
	}
}

func TestForwarderBatchesAtFifty(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	f := newForwarder(func(recs []core.ErrorRecord) error {
		mu.Lock()
		sizes = append(sizes, len(recs))
		mu.Unlock()
		return nil
	}, errlog.For("web"), time.Now, time.Hour)
	defer f.Close()
	for range 120 {
		f.Write(errlog.Record{Level: errlog.LevelWarn, Component: "web", Msg: "m"})
	}
	waitFor(t, "two full batches", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sizes) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if sizes[0] != forwardBatch || sizes[1] != forwardBatch {
		t.Fatalf("batch sizes %v", sizes)
	}
}

func TestForwarderFailureDoesNotLoop(t *testing.T) {
	logger, lines := errlogtest.New(t)
	var mu sync.Mutex
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	sink := &reportSink{err: errors.New("daemon gone")}
	f := newForwarder(sink.report, logger, clock, 5*time.Millisecond)
	defer f.Close()
	for i := range 5 {
		f.Write(errlog.Record{Level: errlog.LevelError, Component: "web", Msg: "m"})
		waitFor(t, "send attempt", func() bool { _, n := sink.snapshot(); return n >= i+1 })
	}
	got := lines()
	if len(got) != 1 || got[0].Level != "INFO" || !strings.Contains(got[0].Msg, "daemon gone") {
		t.Fatalf("lines %+v", got)
	}
	mu.Lock()
	now = now.Add(61 * time.Second)
	mu.Unlock()
	f.Write(errlog.Record{Level: errlog.LevelError, Component: "web", Msg: "m"})
	waitFor(t, "second line", func() bool { return len(lines()) == 2 })
	sink.mu.Lock()
	sink.err = nil
	sink.mu.Unlock()
	f.Write(errlog.Record{Level: errlog.LevelError, Component: "web", Msg: "m"})
	waitFor(t, "delivery", func() bool { recs, _ := sink.snapshot(); return len(recs) > 0 })
	recs, _ := sink.snapshot()
	for _, r := range recs {
		if r.Msg != "m" {
			t.Errorf("record about the forwarder itself: %+v", r)
		}
	}
}

func TestForwardHandlerSendsWarnAndAbove(t *testing.T) {
	sink := &reportSink{}
	buf, fwd := withForwardDefault(t, sink.report)
	l := errlog.For("web").Stamped()
	l.Infof("web: info %d", 1)
	l.Warnf("web: warn %d", 2)
	slog.Error("plain error", "k", "v")
	log.Printf("web: stdlog %s", "x")
	fwd.Close()
	recs, _ := sink.snapshot()
	var msgs []string
	for _, r := range recs {
		msgs = append(msgs, r.Component+"|"+r.Msg)
	}
	if strings.Join(msgs, ",") != "web|web: warn 2,daemon|plain error,stdlog|web: stdlog x" {
		t.Fatalf("forwarded %v", msgs)
	}
	stamp := `\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `
	want := regexp.MustCompile(`^` + stamp + `web: info 1\n` + stamp + `web: warn 2\nplain error\n` + stamp + `web: stdlog x\n$`)
	if !want.MatchString(buf.String()) {
		t.Fatalf("stderr %q", buf.String())
	}
}

func TestWebLogLinesUnchanged(t *testing.T) {
	sink := &reportSink{}
	buf, fwd := withForwardDefault(t, sink.report)
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) {
		return protocol.RenderResult{}, errors.New("boom")
	}
	renderWith(t, m, slotReq("main"))
	if !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d web: plugin demo slot main: boom\n$`).MatchString(buf.String()) {
		t.Fatalf("stderr %q", buf.String())
	}
	fwd.Close()
	recs, _ := sink.snapshot()
	if len(recs) != 1 || recs[0].Component != "web" || recs[0].Msg != "web: plugin demo slot main: boom" {
		t.Fatalf("forwarded %+v", recs)
	}
}

func TestRenderSlotPanicIsFailedCard(t *testing.T) {
	withForwardDefault(t, (&reportSink{}).report)
	m := newFakeManager(demoStatus())
	m.renderFn = func(plugin.UIRequest) (protocol.RenderResult, error) { panic("render boom") }
	start := time.Now()
	out := renderWith(t, m, slotReq("main"))
	if time.Since(start) > slotWebDeadline/2 || !strings.Contains(out, "failed") {
		t.Fatalf("panic render: %s", out)
	}
}

func TestForwarderFoldsRepeatsBeforeSending(t *testing.T) {
	sink := &reportSink{}
	f := newForwarder(sink.report, errlog.For("web"), time.Now, time.Hour)
	semi := errlog.Record{Level: errlog.LevelWarn, Component: "stdlog", ErrID: errlog.ErrID("stdlog", "http: URL query contains semicolon", ""),
		Msg: "http: URL query contains semicolon, which is no longer a supported separator"}
	for range 200 {
		f.Write(semi)
	}
	f.Write(errlog.Record{Level: errlog.LevelError, Component: "web", ErrID: errlog.ErrID("web", "panic", "h"), Msg: "panic: boom"})
	f.Close()
	recs, _ := sink.snapshot()
	counts := map[string]int{}
	for _, r := range recs {
		counts[r.Msg] += max(1, r.Count)
	}
	if len(recs) != 2 || counts[semi.Msg] != 200 || counts["panic: boom"] != 1 {
		t.Fatalf("sent %d records: %v", len(recs), counts)
	}
}

func TestForwarderFloodLeavesBudgetForRealErrors(t *testing.T) {
	const budget = 600
	var mu sync.Mutex
	used, kept := 0, map[string]int{}
	report := func(recs []core.ErrorRecord) error {
		mu.Lock()
		defer mu.Unlock()
		for _, r := range recs {
			if used == budget {
				return nil
			}
			used++
			kept[r.Msg] += max(1, r.Count)
		}
		return nil
	}
	f := newForwarder(report, errlog.For("web"), time.Now, 20*time.Millisecond)
	semi := errlog.Record{Level: errlog.LevelWarn, Component: "stdlog", ErrID: errlog.ErrID("stdlog", "semicolon", ""), Msg: "semicolon"}
	for i := range 6000 {
		f.Write(semi)
		if i%100 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	f.Write(errlog.Record{Level: errlog.LevelError, Component: "web", ErrID: errlog.ErrID("web", "panic", "h"), Msg: "panic: boom"})
	f.Close()
	mu.Lock()
	defer mu.Unlock()
	if kept["panic: boom"] != 1 || used > 100 {
		t.Fatalf("budget used %d, kept %v", used, kept)
	}
}
