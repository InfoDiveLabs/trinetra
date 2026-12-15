package errlog

import (
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func logTo(t *testing.T) (*syncBuf, *Journal, func() []Record) {
	t.Helper()
	j := openTest(t, Options{Host: "h1", Version: "0.8.0"})
	var buf syncBuf
	h := NewHandler(&buf, j)
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf, j, func() []Record {
		j.Flush(time.Second)
		return readLines(t, filepath.Join(j.Dir(), FileName))
	}
}

func readOrNone(t *testing.T, j *Journal) []Record {
	t.Helper()
	j.Flush(time.Second)
	path := filepath.Join(j.Dir(), FileName)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	return readLines(t, path)
}

func TestStderrLineIsMessageOnly(t *testing.T) {
	buf, _, _ := logTo(t)
	For("fleet").Warnf("fleet: child %s rejected: %v", "n1", io.EOF)
	if got := buf.String(); got != "fleet: child n1 rejected: EOF\n" {
		t.Fatalf("stderr %q", got)
	}
}

func TestStampedKeepsLogPrefix(t *testing.T) {
	buf, _, _ := logTo(t)
	For("web").Stamped().Infof("web: x")
	if !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d web: x\n$`).MatchString(buf.String()) {
		t.Fatalf("stderr %q", buf.String())
	}
}

func TestInfoStaysOutOfJournal(t *testing.T) {
	buf, j, _ := logTo(t)
	For("store").Infof("store: opened %s", "db")
	if buf.String() != "store: opened db\n" {
		t.Fatalf("stderr %q", buf.String())
	}
	if recs := readOrNone(t, j); len(recs) != 0 {
		t.Fatalf("journal %+v", recs)
	}
}

func TestWarnAndErrorReachJournal(t *testing.T) {
	_, _, read := logTo(t)
	l := For("notifier")
	l.Warnf("notifier: slow %d", 1)
	l.Errorf("notifier: failed: %v", errors.New("boom"))
	recs := read()
	if len(recs) != 2 {
		t.Fatalf("%d records", len(recs))
	}
	if recs[0].Level != LevelWarn || recs[0].Msg != "notifier: slow 1" || recs[0].Component != "notifier" {
		t.Fatalf("warn %+v", recs[0])
	}
	if recs[1].Level != LevelError || recs[1].Msg != "notifier: failed: boom" {
		t.Fatalf("error %+v", recs[1])
	}
	if len(recs[0].Fields) != 0 {
		t.Fatalf("fields %v", recs[0].Fields)
	}
}

func warnFromA(l Logger, n int) { l.Warnf("collector: sample %d failed", n) }

func warnFromB(l Logger, n int) { l.Warnf("collector: sample %d failed", n) }

func TestErrIDFromTemplateNotArgs(t *testing.T) {
	_, _, read := logTo(t)
	l := For("collector")
	for _, n := range []int{1, 2} {
		warnFromA(l, n)
	}
	warnFromB(l, 3)
	ids := map[string]string{}
	for _, r := range read() {
		ids[r.Msg] = r.ErrID
	}
	a1, a2, b := ids["collector: sample 1 failed"], ids["collector: sample 2 failed"], ids["collector: sample 3 failed"]
	if a1 == "" || a1 != a2 {
		t.Fatalf("same line, different ids: %v", ids)
	}
	if b == "" || b == a1 {
		t.Fatalf("other function, same id: %v", ids)
	}
	if a1 != ErrID("collector", "collector: sample %d failed", "github.com/InfoDiveLabs/trinetra/internal/errlog.warnFromA") {
		t.Fatalf("frame is not the caller: %s", a1)
	}
}

func TestWithAddsFields(t *testing.T) {
	buf, _, read := logTo(t)
	For("control").With("verb", "stop").Warnf("control: refused")
	if buf.String() != "control: refused\n" {
		t.Fatalf("stderr %q", buf.String())
	}
	recs := read()
	if len(recs) != 1 || recs[0].Fields["verb"] != "stop" || len(recs[0].Fields) != 1 {
		t.Fatalf("records %+v", recs)
	}
}

func TestWithDoesNotAlias(t *testing.T) {
	_, _, read := logTo(t)
	base := For("control").With("a", "1")
	x := base.With("b", "2")
	y := base.With("c", "3")
	x.Warnf("x")
	y.Warnf("y")
	for _, r := range read() {
		if r.Msg == "x" && (r.Fields["c"] != "" || r.Fields["b"] != "2") || r.Msg == "y" && r.Fields["b"] != "" {
			t.Fatalf("aliased fields %+v", r)
		}
	}
}

func panicAt(l Logger, v any) {
	l.Panic(v, []byte("goroutine 1 [running]:\nmain.f()"), "trinetra.(*Daemon).loop")
}

func TestPanicRecord(t *testing.T) {
	buf, _, read := logTo(t)
	l := For("watchdog")
	panicAt(l, "first")
	panicAt(l, errors.New("second"))
	if !strings.HasPrefix(buf.String(), "panic: first\n") {
		t.Fatalf("stderr %q", buf.String())
	}
	recs := read()
	if len(recs) != 2 {
		t.Fatalf("%d records", len(recs))
	}
	if recs[0].Level != LevelError || recs[0].Msg != "panic: first" || !strings.Contains(recs[0].Stack, "goroutine 1") {
		t.Fatalf("record %+v", recs[0])
	}
	if recs[0].ErrID != recs[1].ErrID || recs[0].ErrID != ErrID("watchdog", "panic", "trinetra.(*Daemon).loop") {
		t.Fatalf("ids %s %s", recs[0].ErrID, recs[1].ErrID)
	}
	if len(recs[0].Fields) != 0 {
		t.Fatalf("reserved keys leaked into fields: %v", recs[0].Fields)
	}
}

func TestStdLogBridged(t *testing.T) {
	j := openTest(t, Options{Host: "h1"})
	var buf syncBuf
	prev, prevW, prevF := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevW)
		log.SetFlags(prevF)
	})
	old := slog.SetLogLoggerLevel(slog.LevelInfo)
	t.Cleanup(func() { slog.SetLogLoggerLevel(old) })
	Setup(&buf, j)
	log.Printf("x %d", 1)
	if !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d x 1\n$`).MatchString(buf.String()) {
		t.Fatalf("stderr %q", buf.String())
	}
	j.Flush(time.Second)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 1 || recs[0].Component != "stdlog" || recs[0].Msg != "x 1" || recs[0].Level != LevelWarn {
		t.Fatalf("records %+v", recs)
	}
}

func TestZeroLoggerUsable(t *testing.T) {
	var early Logger
	pinned := For("config")
	buf, _, read := logTo(t)
	early.Warnf("zero %s", "a")
	pinned.Errorf("config: bad")
	if buf.String() != "zero a\nconfig: bad\n" {
		t.Fatalf("stderr %q", buf.String())
	}
	recs := read()
	if len(recs) != 2 || recs[0].Component != "daemon" || recs[1].Component != "config" {
		t.Fatalf("records %+v", recs)
	}
}

func TestRecordFromSlogCall(t *testing.T) {
	r := slog.NewRecord(time.Now(), slog.LevelWarn, "disk 91% full", 0)
	r.AddAttrs(slog.Int("pct", 91))
	got, ok := RecordFrom(r, []slog.Attr{slog.String("component", "collector")})
	if !ok || got.Component != "collector" || got.Fields["pct"] != "91" || got.ErrID != ErrID("collector", Template("disk 91% full"), "") {
		t.Fatalf("%v %+v", ok, got)
	}
	r = slog.NewRecord(time.Now(), slog.LevelInfo, "fine", 0)
	if _, ok := RecordFrom(r, nil); ok {
		t.Fatal("info record went to the journal")
	}
}

func TestLoggerHandlerCarriesComponentAndStamp(t *testing.T) {
	buf, _, read := logTo(t)
	slog.NewLogLogger(For("web").Stamped().Handler(), slog.LevelWarn).Printf("http: accept error %d", 3)
	if !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d http: accept error 3\n$`).MatchString(buf.String()) {
		t.Fatalf("stderr %q", buf.String())
	}
	if recs := read(); len(recs) != 1 || recs[0].Component != "web" || recs[0].Msg != "http: accept error 3" {
		t.Fatalf("records %+v", recs)
	}
}
