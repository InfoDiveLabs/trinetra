package errlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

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
	j.Flush(time.Second)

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

func TestFoldWithinWindow(t *testing.T) {
	clk := newClock()
	j := openTest(t, Options{Now: clk.Now})
	for i := 0; i < 1000; i++ {
		j.Write(Record{Component: "web", Msg: fmt.Sprintf("request %d failed", i)})
		clk.Add(10 * time.Millisecond)
	}
	if !j.wait(time.Second) {
		t.Fatal("writer did not drain")
	}
	path := filepath.Join(j.Dir(), FileName)
	if recs := readLines(t, path); len(recs) != 1 || recs[0].Count != 1 {
		t.Fatalf("before the window closed: %+v", recs)
	}
	clk.Add(61 * time.Second)
	j.Write(Record{Component: "other", Msg: "unrelated"})
	if !j.wait(time.Second) {
		t.Fatal("writer did not drain")
	}
	recs := readLines(t, path)
	if len(recs) != 3 {
		t.Fatalf("%d lines: %+v", len(recs), recs)
	}
	if recs[1].ErrID != recs[0].ErrID || recs[1].Count != 999 {
		t.Fatalf("fold line %+v", recs[1])
	}
	if recs[1].Msg != "request 999 failed" {
		t.Fatalf("fold line carries %q, want the last repeat", recs[1].Msg)
	}
	if recs[2].Component != "other" {
		t.Fatalf("third line %+v", recs[2])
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
	j.Flush(time.Second)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != 2 || recs[0].Host != "a" || recs[1].Host != "b" || recs[0].Count != 1 || recs[1].Count != 1 {
		t.Fatalf("%+v", recs)
	}
}

func TestFoldWindowLimit(t *testing.T) {
	j := openTest(t, Options{})
	for i := 0; i < maxWindows+10; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: "m"})
	}
	for i := 0; i < 2; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", maxWindows+5), Msg: "m"})
	}
	j.wait(time.Second)
	recs := readLines(t, filepath.Join(j.Dir(), FileName))
	if len(recs) != maxWindows+12 {
		t.Fatalf("%d lines, want %d", len(recs), maxWindows+12)
	}
}

func TestRotatesAtLimit(t *testing.T) {
	j := openTest(t, Options{MaxBytes: 2048, Keep: 3})
	msg := strings.Repeat("m", 150)
	for i := 0; i < 200; i++ {
		j.Write(Record{Component: "web", ErrID: fmt.Sprintf("%012x", i), Msg: msg})
	}
	j.Flush(5 * time.Second)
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
	j.Flush(2 * time.Second)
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
	j.Flush(time.Second)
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
	j.Flush(time.Second)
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
	j.Flush(time.Second)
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
	j.Flush(time.Second)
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
	j.Flush(time.Second)
	if recs := readLines(t, filepath.Join(j.Dir(), FileName)); len(recs) != 2 {
		t.Fatalf("%+v", recs)
	}
	if !strings.Contains(stderr.String(), "journal: panic") {
		t.Fatalf("stderr %q", stderr.String())
	}
}
