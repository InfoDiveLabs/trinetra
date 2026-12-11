package errlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const flushWait = time.Minute

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func readLines(t *testing.T, path string) []Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

func openTest(t *testing.T, o Options) *Journal {
	t.Helper()
	if o.Dir == "" {
		o.Dir = Dir(t.TempDir())
	}
	if o.Stderr == nil {
		o.Stderr = &syncBuf{}
	}
	j := Open(o)
	t.Cleanup(j.Close)
	return j
}

func TestWriteAppendsOneJSONLine(t *testing.T) {
	clk := newClock()
	j := openTest(t, Options{Host: "h1", Version: "0.8.0", Now: clk.Now})
	j.Write(Record{Level: LevelError, Component: "fleet", Msg: "child 12 rejected", Fields: map[string]string{"node": "n1"}})
	j.Flush(flushWait)

	path := filepath.Join(j.Dir(), FileName)
	recs := readLines(t, path)
	if len(recs) != 1 {
		t.Fatalf("%d lines", len(recs))
	}
	want := Record{
		Time:      clk.Now().Format(time.RFC3339Nano),
		Level:     LevelError,
		Component: "fleet",
		ErrID:     ErrID("fleet", "child 0 rejected", ""),
		Msg:       "child 12 rejected",
		Fields:    map[string]string{"node": "n1"},
		Host:      "h1",
		Version:   "0.8.0",
		Count:     1,
	}
	got := recs[0]
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(j.Dir()); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v %v", fi.Mode(), err)
	}
}

func sentinel(o *Options) func(t *testing.T, j *Journal, msg string) {
	seen := make(chan string, 16)
	next := o.OnWrite
	o.OnWrite = func(r Record) {
		if r.Component == "sentinel" {
			seen <- r.Msg
		}
		if next != nil {
			next(r)
		}
	}
	return func(t *testing.T, j *Journal, msg string) {
		t.Helper()
		j.Write(Record{Component: "sentinel", ErrID: ErrID("sentinel", msg, ""), Msg: msg})
		select {
		case got := <-seen:
			if got != msg {
				t.Fatalf("sentinel %q, want %q", got, msg)
			}
		case <-time.After(flushWait):
			t.Fatalf("sentinel %q not written", msg)
		}
	}
}

func TestFoldWithinWindow(t *testing.T) {
	clk := newClock()
	o := Options{Now: clk.Now}
	mark := sentinel(&o)
	j := openTest(t, o)
	for i := 0; i < 1000; i++ {
		j.Write(Record{Component: "web", Msg: fmt.Sprintf("request %d failed", i)})
		clk.Add(10 * time.Millisecond)
	}
	mark(t, j, "s1")
	path := filepath.Join(j.Dir(), FileName)
	if recs := readLines(t, path); len(recs) != 2 || recs[0].Count != 1 || recs[1].Msg != "s1" {
		t.Fatalf("before the window closed: %+v", recs)
	}
	clk.Add(61 * time.Second)
	mark(t, j, "s2")
	recs := readLines(t, path)
	if len(recs) != 4 {
		t.Fatalf("%d lines: %+v", len(recs), recs)
	}
	if recs[2].ErrID != recs[0].ErrID || recs[2].Count != 999 {
		t.Fatalf("fold line %+v", recs[2])
	}
	if recs[2].Msg != "request 999 failed" {
		t.Fatalf("fold line carries %q, want the last repeat", recs[2].Msg)
	}
	if recs[3].Msg != "s2" {
		t.Fatalf("last line %+v", recs[3])
	}
}

func TestDropReportsSumAcrossBursts(t *testing.T) {
	clk := newClock()
	entered := make(chan struct{})
	release := make(chan struct{})
	queued := make(chan struct{}, 1000)
	o := Options{Now: clk.Now, Queue: 4, OnWrite: func(r Record) {
		if r.Msg == "m" {
			queued <- struct{}{}
		}
		if r.Msg == "block" {
			entered <- struct{}{}
			<-release
		}
	}}
	mark := sentinel(&o)
	j := openTest(t, o)
	path := filepath.Join(j.Dir(), FileName)
	drops := func() []string {
		var out []string
		for _, r := range readLines(t, path) {
			if r.Component == "journal" {
				if r.Count != 1 || r.ErrID == "" {
					t.Fatalf("drop line folded: %+v", r)
				}
				out = append(out, r.Msg)
			}
		}
		return out
	}
	burst := func(b int) {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("b%011d", b), Msg: "block"})
		<-entered
		for i := 0; i < 100; i++ {
			j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%06d%06d", b, i), Msg: "m"})
		}
		release <- struct{}{}
		for i := 0; i < 4; i++ {
			<-queued
		}
		mark(t, j, fmt.Sprintf("after %d", b))
	}
	burst(1)
	if got := drops(); fmt.Sprint(got) != "[journal: 96 records dropped]" {
		t.Fatalf("after burst 1: %q", got)
	}
	burst(2)
	burst(3)
	if got := drops(); len(got) != 1 {
		t.Fatalf("more than one drop line in a window: %q", got)
	}
	clk.Add(FoldWindow)
	mark(t, j, "later")
	mark(t, j, "later2")
	want := "[journal: 96 records dropped journal: 192 records dropped]"
	if got := drops(); fmt.Sprint(got) != want {
		t.Fatalf("drops %q, want %s", got, want)
	}
	burst(4)
	j.Flush(flushWait)
	if got := drops(); len(got) != 3 || got[2] != "journal: 96 records dropped" {
		t.Fatalf("flush did not write the pending drops: %q", got)
	}
}

func TestFoldWindowMemoryBounded(t *testing.T) {
	j := openTest(t, Options{MaxBytes: 1 << 30})
	fields := map[string]string{}
	for i := 0; i < MaxFields; i++ {
		fields[fmt.Sprintf("k%02d", i)] = strings.Repeat("v", MaxFieldValue)
	}
	big := Record{Component: "web", Msg: "m", Stack: "s", Fields: fields}
	const n = 60
	for round := 0; round < 2; round++ {
		for i := 0; i < n; i++ {
			r := big
			r.ErrID = fmt.Sprintf("%012x", i)
			j.Write(r)
		}
	}
	j.Flush(flushWait)
	if j.winBytes != 0 {
		t.Fatalf("window bytes %d after flush", j.winBytes)
	}
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2*n {
		t.Fatalf("%d lines", len(recs))
	}
	var full, slim int
	for _, r := range recs[n:] {
		switch {
		case len(r.Fields) == MaxFields && r.Stack == "s":
			full++
		case r.Fields == nil && r.Stack == "" && r.Msg == "m" && r.Count == 1:
			slim++
		default:
			t.Fatalf("fold line %+v", r)
		}
	}
	if slim == 0 || full*recSize(Clean(big)) > maxWindowBytes {
		t.Fatalf("full %d slim %d", full, slim)
	}
}

func TestWriterHealsTornLine(t *testing.T) {
	dir := Dir(t.TempDir())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(`{"time":"2026-12-11T03:00:00Z","lev`), 0o600); err != nil {
		t.Fatal(err)
	}
	j := openTest(t, Options{Dir: dir})
	j.Write(Record{Component: "web", Msg: "after crash"})
	j.Write(Record{Component: "web", Msg: "next"})
	j.Flush(flushWait)
	var got []string
	if err := Scan(dir, func(r Record) bool { got = append(got, r.Msg); return true }); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[after crash next]" {
		t.Fatalf("read %q", got)
	}
	b, _ := os.ReadFile(path)
	if strings.Count(string(b), "\n") != 3 {
		t.Fatalf("file %q", b)
	}
}

func TestCountClamped(t *testing.T) {
	j := openTest(t, Options{})
	for i := 0; i < 3; i++ {
		j.Write(Record{Component: "fleet", Msg: "x", Count: math.MaxInt})
	}
	j.Close()
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2 || recs[0].Count != maxCount || recs[1].Count != 2*maxCount {
		t.Fatalf("%+v", recs)
	}
}

func TestTightensExistingDir(t *testing.T) {
	dir := Dir(t.TempDir())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	j := openTest(t, Options{Dir: dir})
	j.Write(Record{Component: "web", Msg: "m"})
	j.Flush(flushWait)
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v %v", fi.Mode(), err)
	}
}

func TestPanicDuringDrainKeepsRest(t *testing.T) {
	for n := 0; n < 20; n++ {
		entered := make(chan struct{})
		release := make(chan struct{})
		j := openTest(t, Options{OnWrite: func(r Record) {
			if r.Msg == "block" {
				close(entered)
				<-release
				return
			}
			panic("boom")
		}})
		j.Write(Record{Component: "web", Msg: "block"})
		<-entered
		for i := 0; i < 5; i++ {
			j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: "m"})
		}
		closed := make(chan struct{})
		go func() { j.Close(); close(closed) }()
		for !closedNow(j) {
			time.Sleep(time.Millisecond)
		}
		close(release)
		<-closed
		if recs := readLines(t, filepath.Join(j.Dir(), FileName)); len(recs) != 6 {
			t.Fatalf("run %d: %d lines", n, len(recs))
		}
	}
}

func TestFoldAddsIncomingCounts(t *testing.T) {
	j := openTest(t, Options{})
	for i := 0; i < 3; i++ {
		j.Write(Record{Component: "fleet", Msg: "x", Host: "c1", Count: 10})
	}
	j.Close()
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2 || recs[0].Count != 10 || recs[1].Count != 20 {
		t.Fatalf("%+v", recs)
	}
}

func TestFoldPerHost(t *testing.T) {
	j := openTest(t, Options{})
	j.Write(Record{Component: "web", Msg: "boom", Host: "a"})
	j.Write(Record{Component: "web", Msg: "boom", Host: "b"})
	j.Flush(flushWait)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2 || recs[0].Host != "a" || recs[1].Host != "b" || recs[0].Count != 1 || recs[1].Count != 1 {
		t.Fatalf("%+v", recs)
	}
}

func TestFoldWindowLimit(t *testing.T) {
	j := openTest(t, Options{Queue: 2 * maxWindows})
	for i := 0; i < maxWindows+10; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: "m"})
	}
	for i := 0; i < 2; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", maxWindows+5), Msg: "m"})
	}
	j.Flush(flushWait)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != maxWindows+12 {
		t.Fatalf("%d lines, want %d", len(recs), maxWindows+12)
	}
	for _, r := range recs {
		if r.Component != "web" || r.Count != 1 {
			t.Fatalf("unexpected line %+v", r)
		}
	}
}

func TestRotatesAtLimit(t *testing.T) {
	j := openTest(t, Options{MaxBytes: 2048, Keep: 3})
	msg := strings.Repeat("m", 150)
	for i := 0; i < 200; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: msg})
	}
	j.Flush(flushWait)
	ents, err := os.ReadDir(j.Dir())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
		fi, _ := e.Info()
		if fi.Size() > 2048 {
			t.Errorf("%s is %d bytes", e.Name(), fi.Size())
		}
	}
	sort.Strings(names)
	want := []string{FileName, FileName + ".1", FileName + ".2", FileName + ".3"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("files %v, want %v", names, want)
	}
}

func TestQueueFullCountsDropped(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	j := openTest(t, Options{Queue: 4, OnWrite: func(Record) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}})
	j.Write(Record{Component: "web", ErrID: "000000000000", Msg: "first"})
	<-entered
	start := time.Now()
	for i := 1; i <= 100; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: "m"})
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("100 writes took %v", d)
	}
	close(release)
	j.Flush(flushWait)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	var found bool
	for _, r := range recs {
		if r.Component == "journal" && r.Msg == "journal: 96 records dropped" && r.Level == LevelWarn {
			found = true
		}
	}
	if !found || len(recs) != 6 {
		t.Fatalf("%d lines, dropped line found %v: %+v", len(recs), found, recs)
	}
}

func TestWriteFailureLoggedOnceNeverFailsCaller(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "state")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stderr := &syncBuf{}
	j := openTest(t, Options{Dir: Dir(blocker), Stderr: stderr})
	for i := 0; i < 10; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: "m"})
	}
	j.Flush(flushWait)
	if n := strings.Count(stderr.String(), "not written"); n != 1 {
		t.Fatalf("%d stderr lines: %q", n, stderr.String())
	}
	want := "journal: " + filepath.Join(Dir(blocker), FileName) + " not written: "
	if !strings.HasPrefix(stderr.String(), want) || !strings.HasSuffix(stderr.String(), "\n") {
		t.Fatalf("stderr %q", stderr.String())
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	j.Write(Record{Component: "web", ErrID: "aaaaaaaaaaaa", Msg: "later"})
	j.Flush(flushWait)
	recs := readLines(t, filepath.Join(Dir(blocker), FileName))
	if len(recs) != 1 || recs[0].Msg != "later" {
		t.Fatalf("%+v", recs)
	}
}

func TestRefusesSymlink(t *testing.T) {
	dir := Dir(t.TempDir())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	stderr := &syncBuf{}
	j := openTest(t, Options{Dir: dir, Stderr: stderr})
	j.Write(Record{Component: "web", Msg: "m"})
	j.Flush(flushWait)
	if b, _ := os.ReadFile(target); len(b) != 0 {
		t.Fatalf("target written: %q", b)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o644 {
		t.Fatalf("target mode changed to %v", fi.Mode())
	}
	if !strings.Contains(stderr.String(), "not written") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestRefusesNonRegular(t *testing.T) {
	dir := Dir(t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	j := openTest(t, Options{Dir: dir})
	if err := j.WriteSync(Record{Component: "web", Msg: "m"}); err == nil {
		t.Fatal("wrote to a directory")
	}
}

func TestNilJournal(t *testing.T) {
	var j *Journal
	j.Write(Record{Msg: "m"})
	j.Flush(flushWait)
	j.Close()
	if err := j.WriteSync(Record{Msg: "m"}); err != nil {
		t.Fatal(err)
	}
	if j.Dir() != "" {
		t.Fatal(j.Dir())
	}
}

func TestCloseFlushesPendingFold(t *testing.T) {
	j := openTest(t, Options{})
	for i := 0; i < 5; i++ {
		j.Write(Record{Component: "web", Msg: "boom"})
	}
	j.Close()
	j.Close()
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2 || recs[0].Count != 1 || recs[1].Count != 4 {
		t.Fatalf("%+v", recs)
	}
	j.Write(Record{Component: "web", Msg: "after close"})
	if recs := readLines(t, filepath.Join(j.Dir(), FileName)); len(recs) != 3 {
		t.Fatalf("write after close: %d lines", len(recs))
	}
}

func TestWriteSyncWritesNow(t *testing.T) {
	j := openTest(t, Options{Host: "h"})
	if err := j.WriteSync(Record{Level: "ERROR", Component: "daemon", Msg: "fatal 3"}); err != nil {
		t.Fatal(err)
	}
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 1 || recs[0].Host != "h" || recs[0].Count != 1 || recs[0].ErrID != ErrID("daemon", "fatal 0", "") {
		t.Fatalf("%+v", recs)
	}
}

func TestOnWritePanicKeepsWriter(t *testing.T) {
	stderr := &syncBuf{}
	j := openTest(t, Options{Stderr: stderr, OnWrite: func(r Record) {
		if r.Msg == "bad" {
			panic("boom")
		}
	}})
	j.Write(Record{Component: "web", Msg: "bad"})
	j.Write(Record{Component: "web", Msg: "good"})
	j.Flush(flushWait)
	if recs := readLines(t, filepath.Join(j.Dir(), FileName)); len(recs) != 2 {
		t.Fatalf("%+v", recs)
	}
	if !strings.Contains(stderr.String(), "journal: panic") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func closedNow(j *Journal) bool {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.closed
}

func TestWriteSyncBoundedWhenBusy(t *testing.T) {
	j := Open(Options{Dir: t.TempDir()})
	defer j.Close()
	j.wmu.Lock()
	start := time.Now()
	err := j.WriteSync(Record{Msg: "x"})
	j.wmu.Unlock()
	if err == nil || time.Since(start) > syncWait+time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if err := j.WriteSync(Record{Msg: "y"}); err != nil {
		t.Fatal(err)
	}
}

func TestBusyAtHalfQueue(t *testing.T) {
	var nilJ *Journal
	if nilJ.Busy() {
		t.Fatal("nil journal busy")
	}
	j := &Journal{queue: make(chan Record, 4)}
	j.queue <- Record{}
	if j.Busy() {
		t.Fatal("busy at a quarter")
	}
	j.queue <- Record{}
	if !j.Busy() {
		t.Fatal("not busy at half")
	}
}

func TestJournalRedactsEveryWritePath(t *testing.T) {
	const tok = "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw1"
	j := openTest(t, Options{Host: "h"})
	h := NewHandler(&syncBuf{}, j)
	NewLogger(h, "daemon").Errorf("telegram send: %v", fmt.Errorf(`Post "https://api.telegram.org/bot%s/sendMessage": dial tcp: i/o timeout`, tok))
	slog.New(h).Warn("plain", "password", "hunter2", "url", "https://api.telegram.org/bot"+tok+"/getMe")
	j.Write(Record{Level: LevelError, Component: "daemon", Msg: "m", Stack: "goroutine 1\nbot" + tok})
	if err := j.WriteSync(Record{Level: LevelError, Component: "daemon", Msg: "sync bot" + tok}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	got := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(got) != 4 {
		t.Fatalf("records %+v", got)
	}
	for _, r := range got {
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "AAHdqTcv") || strings.Contains(string(b), "hunter2") {
			t.Errorf("secret stored: %s", b)
		}
	}
	found := false
	for _, r := range got {
		found = found || strings.HasPrefix(r.Msg, "telegram send: ") && strings.Contains(r.Msg, "/bot[redacted]/sendMessage")
	}
	if !found {
		t.Errorf("telegram record not kept redacted: %+v", got)
	}
}

func TestJournalRedactionIdempotent(t *testing.T) {
	in := Record{Level: LevelError, Component: "plugin:x", ErrID: "0123456789ab", Host: "h", Version: "v",
		Msg:    RedactSecrets(`Post "https://api.telegram.org/bot123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw1/x" token=abc password=hunter2`),
		Stack:  RedactSecrets("ghp_16C7e42F292c6912E7710c838347Ae178B4a\nAuthorization: Bearer abc.def"),
		Fields: map[string]string{"token": "[redacted]", "argv": RedactSecrets("curl -u bob:pw --password x https://u:p@h/")}, Count: 1}
	j := openTest(t, Options{Host: "h", Version: "v"})
	j.Write(in)
	j.Close()
	got := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	got[0].Time = ""
	if fmt.Sprint(got[0]) != fmt.Sprint(in) {
		t.Fatalf("pre-redacted record changed:\n got %+v\nwant %+v", got[0], in)
	}
}
