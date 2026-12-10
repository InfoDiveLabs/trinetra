package trinetra

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

const crashCfgText = `{"telegram":{"bot_token":"123456789:CRASHSECRETCRASHSECRETCRASHSECRET12"}}`

func crashFixture(t *testing.T) (string, *errlog.Journal) {
	t.Helper()
	state := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(crashCfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	oldState, oldCfg, oldExit := stateDir, cfgPath, exitProcess
	stateDir, cfgPath = state, cfg
	exitProcess = func(int) {}
	t.Cleanup(func() { stateDir, cfgPath, exitProcess = oldState, oldCfg, oldExit })
	j := errlog.Open(errlog.Options{Dir: errlog.Dir(state)})
	t.Cleanup(j.Close)
	return errlog.Dir(state), j
}

func onlyCrash(t *testing.T, dir string) (errlog.CrashReport, []byte) {
	t.Helper()
	list, err := errlog.Crashes(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("crashes %v %v", list, err)
	}
	c, err := errlog.ReadCrash(dir, list[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, list[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	return c, raw
}

func journalRecords(t *testing.T, dir string) []errlog.Record {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, errlog.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var out []errlog.Record
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var r errlog.Record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestFatalExitWritesReportAndReturnsOne(t *testing.T) {
	dir, j := crashFixture(t)
	var buf bytes.Buffer
	old := stderr
	stderr = &buf
	defer func() { stderr = old }()
	if code := fatalExit(j, "daemon", errors.New("listen failed")); code != 1 {
		t.Fatalf("code %d", code)
	}
	if !strings.Contains(buf.String(), "listen failed") {
		t.Fatalf("stderr %q", buf.String())
	}
	c, raw := onlyCrash(t, dir)
	if c.Source != "fatal" || c.Process != "trinetra" || !strings.Contains(c.Stacks, "goroutine ") ||
		!hex64.MatchString(c.ConfigHash) || c.UptimeSec < 0 || c.Record.Msg != "listen failed" || c.Record.Level != errlog.LevelError {
		t.Fatalf("report %+v", c.Record)
	}
	if strings.Contains(string(raw), "CRASHSECRET") || strings.Contains(string(raw), "bot_token") {
		t.Fatal("config in report")
	}
	recs := journalRecords(t, dir)
	if len(recs) != 1 || recs[0].Level != errlog.LevelError || recs[0].Component != "daemon" || recs[0].Msg != "listen failed" {
		t.Fatalf("journal %+v", recs)
	}
}

func TestFatalExitWithoutJournal(t *testing.T) {
	dir, _ := crashFixture(t)
	old := stderr
	stderr = &bytes.Buffer{}
	defer func() { stderr = old }()
	if code := fatalExit(nil, "daemon", errors.New("early")); code != 1 {
		t.Fatalf("code %d", code)
	}
	if c, _ := onlyCrash(t, dir); c.Record.Msg != "early" {
		t.Fatalf("%+v", c.Record)
	}
}

func TestConfigHash(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := configHash(p); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("hash %s", got)
	}
	if got := configHash(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Fatalf("missing %q", got)
	}
}

func TestRecoverMainWritesPanicReport(t *testing.T) {
	if os.Getenv("TRINETRA_RECOVERMAIN_HELPER") == "1" {
		stateDir = os.Getenv("TRINETRA_RECOVERMAIN_STATE")
		cfgPath = filepath.Join(stateDir, "config.json")
		j := errlog.Open(errlog.Options{Dir: errlog.Dir(stateDir)})
		defer recoverMain(j)
		panic("main boom")
	}
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte(crashCfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoverMainWritesPanicReport$")
	cmd.Env = append(os.Environ(), "TRINETRA_RECOVERMAIN_HELPER=1", "TRINETRA_RECOVERMAIN_STATE="+state)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "main boom") {
		t.Fatalf("stderr %s", out)
	}
	dir := errlog.Dir(state)
	c, raw := onlyCrash(t, dir)
	if c.Source != "panic" || !strings.Contains(c.Record.Msg, "main boom") || !strings.Contains(c.Stacks, "goroutine ") || !hex64.MatchString(c.ConfigHash) {
		t.Fatalf("report %+v", c)
	}
	if strings.Contains(string(raw), "CRASHSECRET") {
		t.Fatal("config in report")
	}
	recs := journalRecords(t, dir)
	if len(recs) != 1 || recs[0].Level != errlog.LevelError || recs[0].Component != "daemon" || recs[0].Stack == "" {
		t.Fatalf("journal %+v", recs)
	}
}

func TestFatalExitPrintsFirstAndSurvivesFailedWrite(t *testing.T) {
	state := t.TempDir()
	blocker := filepath.Join(state, "errors")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	oldState, oldErr, oldExit := stateDir, stderr, exitProcess
	var buf bytes.Buffer
	stateDir, stderr = state, &buf
	exitProcess = func(int) {}
	defer func() { stateDir, stderr, exitProcess = oldState, oldErr, oldExit }()
	if code := fatalExit(nil, "daemon", errors.New("bind failed")); code != 1 {
		t.Fatalf("code %d", code)
	}
	if !strings.HasPrefix(buf.String(), "bind failed\n") {
		t.Fatalf("stderr %q", buf.String())
	}
}

func TestFatalExitNilError(t *testing.T) {
	crashFixture(t)
	old := stderr
	stderr = &bytes.Buffer{}
	defer func() { stderr = old }()
	if code := fatalExit(nil, "daemon", nil); code != 1 {
		t.Fatalf("code %d", code)
	}
}

func TestFatalPathExitsWhenWriteHangs(t *testing.T) {
	if mode := os.Getenv("TRINETRA_HANG_HELPER"); mode != "" {
		stateDir = t.TempDir()
		crashDeadline = 300 * time.Millisecond
		writeCrashReport = func(string, errlog.CrashReport) (string, error) { select {} }
		if mode == "panic" {
			defer recoverMain(nil)
			panic("hang boom")
		}
		code := fatalExit(nil, "daemon", errors.New("hang fatal"))
		os.Exit(code + 40)
	}
	for _, tc := range []struct {
		mode, want string
		code       int
	}{{"fatal", "hang fatal", 1}, {"panic", "hang boom", 2}} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestFatalPathExitsWhenWriteHangs$")
		cmd.Env = append(os.Environ(), "TRINETRA_HANG_HELPER="+tc.mode)
		start := time.Now()
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != tc.code {
			t.Fatalf("%s: %v\n%s", tc.mode, err, out)
		}
		if time.Since(start) > 10*time.Second || !strings.Contains(string(out), tc.want) {
			t.Fatalf("%s: %v\n%s", tc.mode, time.Since(start), out)
		}
	}
}

func TestConfigHashRefusesFifoAndHuge(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- configHash(fifo) }()
	select {
	case h := <-done:
		if h != "" {
			t.Fatalf("fifo hash %q", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("configHash blocked on a fifo")
	}
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, make([]byte, maxConfigHash+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := configHash(big); h != "" {
		t.Fatalf("huge hash %q", h)
	}
	if h := configHash(dir); h != "" {
		t.Fatalf("dir hash %q", h)
	}
}

func TestImportBrokerErrors(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "plugins")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := func(i int) string {
		return fmt.Sprintf(`{"time":"2026-11-0%dT10:00:00Z","plugin":"ctl","permission":"docker.control","verb":"stop","target":"web-%d","kind":"timeout","error":"stop web-%d timed out","timeout_ms":8000,"argv":["docker","stop","--","web-%d"],"exit_code":137,"elapsed_ms":9000,"kill_attempts":[{"at_ms":8000,"signal":"SIGTERM","to":"pid 4"}],"stderr_tail":"err %d","stdout_tail":""}`, i, i, i, i, i)
	}
	files := map[string][]string{
		"broker-errors.jsonl.2": {line(1), line(2)},
		"broker-errors.jsonl.1": {`{"kind":"dropped","n":3}`, line(3)},
		"broker-errors.jsonl":   {line(4), line(5), line(6)},
	}
	for name, ls := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(ls, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	jdir := errlog.Dir(state)
	j := errlog.Open(errlog.Options{Dir: jdir, Stderr: io.Discard})
	importBrokerErrors(state, j)
	importBrokerErrors(state, j)
	j.Close()
	recs := journalRecords(t, jdir)
	if len(recs) != 6 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	for i, r := range recs {
		n := i + 1
		if r.Time != fmt.Sprintf("2026-11-0%dT10:00:00Z", n) || r.Component != "broker:docker.control" || r.Level != errlog.LevelError ||
			r.Msg != fmt.Sprintf("stop web-%d timed out", n) || r.ErrID != errlog.ErrID("broker:docker.control", "stop timeout", "") ||
			r.Fields["argv"] != fmt.Sprintf("docker stop -- web-%d", n) || r.Fields["stderr_tail"] != fmt.Sprintf("err %d", n) ||
			r.Fields["exit_code"] != "137" || r.Fields["kill_attempts"] == "" {
			t.Errorf("record %d: %+v", i, r)
		}
		if _, ok := r.Fields["stdout_tail"]; ok {
			t.Errorf("record %d kept an empty stdout_tail", i)
		}
	}
	for name := range files {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", name, err)
		}
	}
	j2 := errlog.Open(errlog.Options{Dir: errlog.Dir(t.TempDir()), Stderr: io.Discard})
	importBrokerErrors(filepath.Join(t.TempDir(), "missing"), j2)
	j2.Close()
	if _, err := os.Stat(filepath.Join(j2.Dir(), errlog.FileName)); !os.IsNotExist(err) {
		t.Errorf("missing dir wrote a journal: %v", err)
	}
}
