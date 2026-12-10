package pluginhost

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestLogRateLimitDropsAndCounts(t *testing.T) {
	log, lines := errlogtest.New(t)
	l := NewLogSink(log, func() time.Time { return fixedNow })
	for i := 0; i < 100; i++ {
		if err := l.Log("probe", protocol.LogEntry{Level: "info", Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(lines()) != 50 || l.Dropped("probe") != 50 {
		t.Fatalf("kept=%d dropped=%d", len(lines()), l.Dropped("probe"))
	}
	if got := lines()[0]; got.Msg != "plugin probe: [info] m" || got.Level != "INFO" {
		t.Fatalf("line %+v", got)
	}
	if l.Dropped("other") != 0 {
		t.Fatal("counter shared")
	}
}

func TestLogStripsControlChars(t *testing.T) {
	log, lines := errlogtest.New(t)
	l := NewLogSink(log, func() time.Time { return fixedNow })
	_ = l.Log("probe", protocol.LogEntry{Level: "warn", Message: "a\x1b[31mb\nc\x00d" + strings.Repeat("é", 2000)})
	if got := lines(); len(got) != 1 || strings.ContainsAny(got[0].Msg, "\x1b\n\x00") {
		t.Fatalf("%q", got)
	}
	msg := l.Recent("probe")[0].Message
	if !strings.HasPrefix(msg, "a[31mb cd") || len([]rune(msg)) != 1024 {
		t.Fatalf("msg %q len=%d", msg[:20], len([]rune(msg)))
	}
	if err := l.Log("probe", protocol.LogEntry{Level: "trace", Message: "x"}); err == nil {
		t.Fatal("bad level accepted")
	}
}

func TestRecentRingKeepsLast50(t *testing.T) {
	now := fixedNow
	l := NewLogSink(errlog.Logger{}, func() time.Time { return now })
	for i := 0; i < 80; i++ {
		now = now.Add(time.Second)
		_ = l.Log("probe", protocol.LogEntry{Level: "info", Message: fmt.Sprint(i)})
	}
	r := l.Recent("probe")
	if len(r) != 50 || r[0].Message != "30" || r[49].Message != "79" {
		t.Fatalf("len=%d first=%s last=%s", len(r), r[0].Message, r[len(r)-1].Message)
	}
	if r[0].Time == 0 {
		t.Fatal("time not stamped")
	}
}

func TestStatusValidatesState(t *testing.T) {
	l := NewLogSink(errlog.Logger{}, nil)
	if err := l.SetStatus("probe", protocol.StatusReport{State: "great"}, 5); err == nil {
		t.Fatal("bad state accepted")
	}
	if err := l.SetStatus("probe", protocol.StatusReport{State: "degraded", Message: "slow"}, 9); err != nil {
		t.Fatal(err)
	}
	s, at := l.Status("probe")
	if s.State != "degraded" || s.Message != "slow" || at != 9 {
		t.Fatalf("%+v %d", s, at)
	}
	l.Forget("probe")
	if s, at := l.Status("probe"); s.State != "" || at != 0 {
		t.Fatal("not forgotten")
	}
}

func TestWarnAndErrorLogLinesJournaled(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.1", true)
	_ = r.h.Log("demo", protocol.LogEntry{Level: "warn", Message: "disk\x1b slow"})
	_ = r.h.Log("demo", protocol.LogEntry{Level: "error", Message: "write failed 42"})
	recs := j.all()
	if len(recs) != 2 {
		t.Fatalf("records %+v", recs)
	}
	if recs[0].Level != errlog.LevelWarn || recs[0].Component != "plugin:demo" || recs[0].Msg != "disk slow" {
		t.Fatalf("warn %+v", recs[0])
	}
	if recs[1].Level != errlog.LevelError || recs[1].Msg != "write failed 42" || recs[1].ErrID != errlog.ErrID("plugin:demo", "write failed 0", "") {
		t.Fatalf("error %+v", recs[1])
	}
}

func TestInfoLogLineNotJournaled(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.1", true)
	_ = r.h.Log("demo", protocol.LogEntry{Level: "info", Message: "x"})
	_ = r.h.Log("demo", protocol.LogEntry{Level: "debug", Message: "x"})
	if n := len(j.all()); n != 0 {
		t.Fatalf("%d records", n)
	}
}

func TestLogLineStderrUnchanged(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.1", true)
	_ = r.h.Log("demo", protocol.LogEntry{Level: "warn", Message: "x"})
	got := r.lines()
	if len(got) != 1 || got[0].Msg != "plugin demo: [warn] x" || got[0].Level != "INFO" {
		t.Fatalf("lines %+v", got)
	}
}
