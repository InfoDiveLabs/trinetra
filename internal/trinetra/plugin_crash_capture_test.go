package trinetra

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

var crashErrID = errlog.ErrID("plugin:demo", "plugin exited", "")

type tailedProc struct {
	*fakeProc
	tail string
}

func (p tailedProc) Tail() string {
	var tb tailBuffer
	_, _ = tb.Write([]byte(p.tail))
	return tb.Tail()
}

func withDaemonJournal(t *testing.T) (*lockedLogBuf, *errlog.Journal) {
	t.Helper()
	buf, j := withJournal(t)
	prev := daemonJournal
	daemonJournal = j
	t.Cleanup(func() { daemonJournal = prev })
	return buf, j
}

func crashRecords(t *testing.T, j *errlog.Journal) []errlog.Record {
	t.Helper()
	var out []errlog.Record
	for _, r := range flushedRecords(t, j) {
		if r.ErrID == crashErrID {
			out = append(out, r)
		}
	}
	return out
}

func waitCrashRecords(t *testing.T, j *errlog.Journal, n int) []errlog.Record {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rs := crashRecords(t, j)
		if len(rs) >= n || time.Now().After(deadline) {
			return rs
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func idleProc() *fakeProc { return newFakeProc() }

func TestTailBufferKeepsLast4K(t *testing.T) {
	var tb tailBuffer
	var all []byte
	for i := 0; i < 10<<10/100; i++ {
		chunk := []byte(fmt.Sprintf("%-99s\n", fmt.Sprintf("line %d of plugin output", i)))
		all = append(all, chunk...)
		if n, err := tb.Write(chunk); n != 100 || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if got, want := string(tb.Bytes()), string(all[len(all)-4096:]); got != want {
		t.Fatalf("tail has %d bytes, want the last 4096", len(got))
	}
	kept := string(all[len(all)-4096:])
	if got, want := tb.Tail(), strings.TrimRight(kept[strings.IndexByte(kept, '\n')+1:], "\n"); got != want {
		t.Fatalf("Tail() = %d bytes, want %d", len(got), len(want))
	}
	big := bytes.Repeat([]byte("z"), 9000)
	_, _ = tb.Write(big)
	if got := tb.Bytes(); len(got) != 4096 || got[0] != 'z' {
		t.Fatalf("large write kept %d bytes", len(got))
	}
}

func TestCrashRecordHasTailAndRestarts(t *testing.T) {
	fastSupervisor(t)
	_, j := withDaemonJournal(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		defer mu.Unlock()
		starts++
		if starts > 1 {
			return idleProc(), nil
		}
		p := tailedProc{fakeProc: newFakeProc(), tail: "fatal: bad config\n"}
		p.exit(errors.New("exit status 1"))
		return p, nil
	})
	sup := newPluginSupervisor(&pluginDeps{}, nil)
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	rs := waitCrashRecords(t, j, 1)
	_ = sup.Stop("demo")
	if len(rs) != 1 {
		t.Fatalf("crash records = %+v", rs)
	}
	r := rs[0]
	if r.Level != errlog.LevelError || r.Component != "plugin:demo" || r.Msg != "plugin exited: exit status 1" {
		t.Fatalf("record = %+v", r)
	}
	if r.Fields["stderr_tail"] != "fatal: bad config" || r.Fields["restarts"] != "1" || r.Fields["plugin_version"] != "1.0.0" {
		t.Fatalf("fields = %v", r.Fields)
	}
}

func TestRepeatedCrashesFold(t *testing.T) {
	fastSupervisor(t)
	_, j := withDaemonJournal(t)
	rec, bin := pluginTestRecord(t, "binary")
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		p := tailedProc{fakeProc: newFakeProc(), tail: "boom"}
		p.exit(errors.New("exit status 1"))
		return p, nil
	})
	failed := make(chan string, 1)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{deliverAlert: func(Alert) {}, now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(_, reason string, _ func() bool) { failed <- reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("breaker did not trip")
	}
	_ = sup.Stop("demo")
	j.Close()
	var all []errlog.Record
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { all = append(all, r); return true }); err != nil {
		t.Fatal(err)
	}
	var counts []int
	loop := 0
	for _, r := range all {
		if r.ErrID == crashErrID {
			counts = append(counts, r.Count)
		}
		if r.ErrID != crashErrID && strings.Contains(r.Msg, "exited") {
			t.Errorf("duplicate exit record: %+v", r)
		}
		if strings.Contains(r.Msg, "crash loop") {
			loop++
			if r.Level != errlog.LevelError {
				t.Errorf("crash-loop level = %s", r.Level)
			}
		}
	}
	if !slices.Equal(counts, []int{1, 4}) {
		t.Fatalf("crash record counts = %v, want [1 4]", counts)
	}
	if loop != 1 {
		t.Fatalf("crash-loop records = %d", loop)
	}
}

func TestStopIsNotACrash(t *testing.T) {
	fastSupervisor(t)
	_, j := withDaemonJournal(t)
	rec, bin := pluginTestRecord(t, "binary")
	started := make(chan struct{}, 1)
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		started <- struct{}{}
		return tailedProc{fakeProc: newFakeProc(), tail: "still running"}, nil
	})
	sup := newPluginSupervisor(&pluginDeps{}, nil)
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("not started")
	}
	_ = sup.Stop("demo")
	if rs := crashRecords(t, j); len(rs) != 0 {
		t.Fatalf("stop wrote %+v", rs)
	}
}

func TestUnitTailFromJournalctl(t *testing.T) {
	want := []string{"journalctl", "-u", "trinetra-plugin@demo.service", "-n", "40", "-o", "cat", "--no-pager"}
	var got []string
	p := &unitProc{unit: pluginUnitName("demo"), x: fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		got = append([]string{name}, args...)
		return []byte("line one\npanic: boom\n"), nil
	}}}
	if tail := p.Tail(); tail != "line one\npanic: boom" {
		t.Fatalf("tail = %q", tail)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("exec = %q", got)
	}

	fastSupervisor(t)
	_, j := withDaemonJournal(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		if name == "journalctl" {
			return []byte("partial"), errors.New("journalctl failed")
		}
		return []byte("ActiveState=failed\nResult=exit-code\n"), nil
	}}
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		defer mu.Unlock()
		starts++
		if starts > 1 {
			return idleProc(), nil
		}
		return &unitProc{unit: pluginUnitName("demo"), x: x, sleep: func(time.Duration) {}}, nil
	})
	sup := newPluginSupervisor(&pluginDeps{}, nil)
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	rs := waitCrashRecords(t, j, 1)
	_ = sup.Stop("demo")
	if len(rs) != 1 || rs[0].Fields["stderr_tail"] != "" || !strings.Contains(rs[0].Msg, "exit-code") {
		t.Fatalf("records = %+v", rs)
	}
}

func TestTailDropsPartialFirstLine(t *testing.T) {
	filler := strings.Repeat("z\n", 2040)
	for _, tc := range []struct{ name, in, leak string }{
		{"key cut off", "password=Sup3rS3cretValueXYZ\n" + strings.Repeat("z\n", 2042), "ValueXYZ"},
		{"token cut", "token ghp_aB1cD3eF5gH7iJ9kL1mN3oP5qR7sT9uV1wX3y\n" + filler, "wX3y"},
		{"no newline", strings.Repeat("A1b2C3d4", 1000), "A1b2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tb tailBuffer
			_, _ = tb.Write([]byte(tc.in))
			if got := tb.Tail(); strings.Contains(got, tc.leak) {
				t.Fatalf("tail leaks %q: %.60q", tc.leak, got)
			}
			p := &unitProc{unit: pluginUnitName("demo"), x: fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(tc.in), nil }}}
			if got := p.Tail(); strings.Contains(got, tc.leak) {
				t.Fatalf("unit tail leaks %q: %.60q", tc.leak, got)
			}
		})
	}
	var tb tailBuffer
	_, _ = tb.Write([]byte("password=hunter2xyz\nok\n"))
	if got := tb.Tail(); !strings.HasPrefix(got, "password=") || strings.Contains(got, "hunter2xyz") || !strings.HasSuffix(got, "\nok") {
		t.Fatalf("unwrapped tail = %q", got)
	}
}

func TestUnitTailUsesInvocation(t *testing.T) {
	const inv = "0123456789abcdef0123456789abcdef"
	var cmds [][]string
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		cmds = append(cmds, append([]string{name}, args...))
		if name == "journalctl" {
			return []byte("this run\n"), nil
		}
		return []byte("ActiveState=failed\nResult=exit-code\nInvocationID=" + inv + "\n"), nil
	}}
	p := &unitProc{unit: pluginUnitName("demo"), x: x, sleep: func(time.Duration) {}}
	if err := p.Wait(); err == nil {
		t.Fatal("wait succeeded")
	}
	if got := p.Tail(); got != "this run" {
		t.Fatalf("tail = %q", got)
	}
	want := []string{"journalctl", "-u", "trinetra-plugin@demo.service", "_SYSTEMD_INVOCATION_ID=" + inv, "-n", "40", "-o", "cat", "--no-pager"}
	if last := cmds[len(cmds)-1]; !slices.Equal(last, want) {
		t.Fatalf("exec = %q", last)
	}
	q := &unitProc{unit: pluginUnitName("demo"), x: fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		cmds = append(cmds, append([]string{name}, args...))
		return []byte("ActiveState=failed\nResult=exit-code\nInvocationID=x -n 9\n"), nil
	}}, sleep: func(time.Duration) {}}
	_ = q.Wait()
	_ = q.Tail()
	if last := cmds[len(cmds)-1]; len(last) != 8 {
		t.Fatalf("bad invocation id used: %q", last)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("EIO") }

func TestOutputSurvivesFailingStdout(t *testing.T) {
	tail := &tailBuffer{}
	w := io.MultiWriter(lenient{failWriter{}}, tail)
	if n, err := w.Write([]byte("hello\n")); n != 6 || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if tail.Tail() != "hello" {
		t.Fatalf("tail = %q", tail.Tail())
	}
}

func TestTailIsSanitized(t *testing.T) {
	var tb tailBuffer
	_, _ = tb.Write([]byte("\x1b[31mred\x1b[0m text\x00 here\r\n\x1b]0;title\x07ok\x1b(B\n\u009b2Jcsi\nghp_abcdefghijklmnopqrstuvwxyz0123456789\n"))
	got := tb.Tail()
	if got != "red text here\nok\ncsi\n[redacted]" {
		t.Fatalf("tail = %q", got)
	}
}

func TestTailWaitIsBounded(t *testing.T) {
	prev := pluginTailWait
	pluginTailWait = 50 * time.Millisecond
	t.Cleanup(func() { pluginTailWait = prev })
	block := make(chan struct{})
	defer close(block)
	p := &unitProc{unit: pluginUnitName("demo"), x: fakeExec{fn: func(string, ...string) ([]byte, error) {
		<-block
		return nil, nil
	}}}
	start := time.Now()
	if got := collectTail(p, make(chan struct{})); got != "" {
		t.Fatalf("tail = %q", got)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("collectTail blocked %v", d)
	}
	stop := make(chan struct{})
	close(stop)
	prevWait := pluginTailWait
	pluginTailWait = time.Hour
	defer func() { pluginTailWait = prevWait }()
	if got := collectTail(p, stop); got != "" {
		t.Fatalf("tail after stop = %q", got)
	}
}

const crashHelperEnv = "TRINETRA_TEST_PLUGIN_CRASH_HELPER"

func TestRealPluginCrashCaptured(t *testing.T) {
	if os.Getenv(crashHelperEnv) == "1" {
		fmt.Fprint(os.Stdout, "starting\n")
		fmt.Fprint(os.Stderr, "\x1b[1mtoken ghp_abcdefghijklmnopqrstuvwxyz0123456789\x1b[0m\n")
		panic("plugin boom")
	}
	fastSupervisor(t)
	_, j := withDaemonJournal(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		defer mu.Unlock()
		starts++
		if starts > 1 {
			return idleProc(), nil
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestRealPluginCrashCaptured$")
		cmd.Env = append(os.Environ(), crashHelperEnv+"=1")
		_, tail := wirePluginOutput(cmd, "demo", pluginLog("demo"))
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &execProc{cmd: cmd, tail: tail}, nil
	})
	sup := newPluginSupervisor(&pluginDeps{}, nil)
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	rs := waitCrashRecords(t, j, 1)
	_ = sup.Stop("demo")
	if len(rs) != 1 {
		t.Fatalf("records = %+v", rs)
	}
	r := rs[0]
	tail := r.Fields["stderr_tail"]
	if r.Msg != "plugin exited: exit status 2" || !strings.Contains(tail, "panic: plugin boom") || !strings.Contains(tail, "goroutine ") || !strings.Contains(tail, "starting") {
		t.Fatalf("record = %+v", r)
	}
	if strings.Contains(tail, "ghp_") || strings.ContainsRune(tail, 0x1b) || len(tail) > tailMax {
		t.Fatalf("tail not cleaned: %q", tail)
	}
	if strings.Contains(r.Msg, "panic") {
		t.Fatalf("plugin output in msg: %q", r.Msg)
	}
}
