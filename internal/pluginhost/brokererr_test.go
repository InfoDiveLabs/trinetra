package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func readBrokerErrors(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func TestBrokerErrorLineOnExecFailure(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		code := 1
		ExecTraceOf(ctx).Set(ExecRecord{Argv: []string{"sudo", "-n", "docker", verb, "--", id}, ExitCode: &code, ElapsedMS: 12,
			Kills:  []KillAttempt{{AtMS: 8000, Signal: "SIGTERM", To: "pid 42", Errno: "EPERM"}},
			Stderr: "Error response from daemon: boom", Stdout: "partial"})
		return nil, errors.New("Error response from daemon: boom")
	}
	if _, err := r.do("start", "web-1", 0, ""); err == nil {
		t.Fatal("want error")
	}
	r.s.Host.d.BrokerErrors.flush()
	path := BrokerErrorsPath(r.state)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	lines := readBrokerErrors(t, path)
	if len(lines) != 1 {
		t.Fatalf("%v", lines)
	}
	l := lines[0]
	want := map[string]any{"plugin": "ctl", "permission": "docker.control", "verb": "start", "target": "web-1", "exit_code": 1.0,
		"timeout_ms": 8000.0, "elapsed_ms": 12.0, "stderr_tail": "Error response from daemon: boom", "stdout_tail": "partial", "kind": "exec"}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("%s = %v, want %v", k, l[k], v)
		}
	}
	if argv, _ := json.Marshal(l["argv"]); string(argv) != `["sudo","-n","docker","start","--","`+cid("web-1")+`"]` {
		t.Errorf("argv %s", argv)
	}
	if k, _ := json.Marshal(l["kill_attempts"]); !strings.Contains(string(k), `"errno":"EPERM"`) {
		t.Errorf("kills %s", k)
	}
	if _, err := time.Parse(time.RFC3339Nano, l["time"].(string)); err != nil {
		t.Error(err)
	}
}

func TestBrokerErrorKinds(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.resolveE = SudoRefusal("Trinetra reaches Docker through sudo and the sudoers rule does not allow \"docker inspect\"; see trinetra doctor")
	if _, err := r.do("start", "web-1", 0, ""); err == nil {
		t.Fatal("want error")
	}
	r.resolveE = nil
	old := controlJobSlack
	controlJobSlack = 20*time.Millisecond - time.Second
	t.Cleanup(func() { controlJobSlack = old })
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		<-ctx.Done()
		return nil, errors.New("signal: terminated")
	}
	res, err := r.do("stop", "web-2", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	r.waitJob(res.Job)
	r.s.Host.d.BrokerErrors.flush()
	lines := readBrokerErrors(t, BrokerErrorsPath(r.state))
	if len(lines) != 2 || lines[0]["kind"] != "sudo" || lines[0]["verb"] != "start" || lines[1]["kind"] != "timeout" || lines[1]["timeout_ms"] != 20.0 {
		t.Fatalf("%v", lines)
	}
}

func TestBrokerErrorOnComposeCheckRefusal(t *testing.T) {
	r := newUpdRig(t, updScope(true, "shop"))
	r.checkFn = func(ComposeProject) error { return errors.New("compose file /srv/shop/compose.yaml uses include") }
	if _, err := r.update("shop", ""); err == nil {
		t.Fatal("want refusal")
	}
	r.s.Host.d.BrokerErrors.flush()
	lines := readBrokerErrors(t, BrokerErrorsPath(r.state))
	if len(lines) != 1 || lines[0]["kind"] != "compose-check" || lines[0]["permission"] != "docker.update" || lines[0]["target"] != "shop" ||
		!strings.Contains(lines[0]["error"].(string), "uses include") {
		t.Fatalf("%v", lines)
	}
	if k := failKind(context.Background(), fmt.Errorf("wrapped: %w", markedCheck{})); k != "compose-check" {
		t.Fatalf("a ComposeCheckFailed error from any seam is a compose-check failure: %s", k)
	}
}

type markedCheck struct{}

func (markedCheck) Error() string       { return "compose file /x uses include" }
func (markedCheck) ComposeCheckFailed() {}

func TestBrokerErrorStillRunningIsNamed(t *testing.T) {
	r := newCtlRig(t, ctlScope(true, allVerbs, "all"))
	r.execFn = func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
		ExecTraceOf(ctx).Set(ExecRecord{Argv: []string{"sudo", "-n", "docker", verb}, StillRunning: true, LingerMS: 30000})
		return nil, errors.New("signal: killed")
	}
	_, err := r.do("start", "web-1", 0, "")
	if err == nil || !strings.Contains(err.Error(), "the Docker command was still running when Trinetra stopped waiting") {
		t.Fatalf("%v", err)
	}
	r.mu.Lock()
	logs := append([]string(nil), r.logs...)
	r.mu.Unlock()
	if len(logs) != 1 || !strings.Contains(logs[0], "still running") || !strings.Contains(logs[0], "docker.control start web-1") {
		t.Fatalf("%q", logs)
	}
}

func TestBrokerErrorsAfterCloseWriteDirectly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugins", "broker-errors.jsonl")
	b := NewBrokerErrors(path, nil, time.Now)
	b.Close()
	b.Report(BrokerError{Plugin: "late"})
	if l := readBrokerErrors(t, path); len(l) != 1 || l[0]["plugin"] != "late" {
		t.Fatalf("%v", l)
	}
}

func TestBrokerErrorsCountDrops(t *testing.T) {
	old := brokerErrQueue
	brokerErrQueue = 2
	t.Cleanup(func() { brokerErrQueue = old })
	path := filepath.Join(t.TempDir(), "plugins", "broker-errors.jsonl")
	b := NewBrokerErrors(path, nil, time.Now)
	b.wmu.Lock()
	for i := 0; i < 10; i++ {
		b.Report(BrokerError{Plugin: fmt.Sprint(i)})
		if i == 0 {
			for !b.queueEmpty() {
				time.Sleep(time.Millisecond)
			}
		}
	}
	b.wmu.Unlock()
	b.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `{"kind":"dropped","n":7}`) || len(readBrokerErrors(t, path)) != 4 {
		t.Fatalf("%s", raw)
	}
}

func TestForgetIsCancelledNotTimeout(t *testing.T) {
	j := NewJobs(time.Now, func(string, string, any) {})
	got := make(chan string, 1)
	if _, err := j.Start("p", KindHost, "host", JobOpts{Timeout: time.Hour}, func(ctx context.Context, _ io.Writer) (any, error) {
		<-ctx.Done()
		k := failKind(ctx, errors.New("signal: terminated"))
		got <- k
		return nil, ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	j.Forget("p")
	if k := <-got; k != "cancelled" {
		t.Fatal(k)
	}
}

func TestBrokerErrorsRotate(t *testing.T) {
	old := brokerErrMax
	brokerErrMax = 400
	t.Cleanup(func() { brokerErrMax = old })
	path := filepath.Join(t.TempDir(), "plugins", "broker-errors.jsonl")
	b := NewBrokerErrors(path, nil, time.Now)
	for i := 0; i < 20; i++ {
		b.Report(BrokerError{Plugin: "p", Verb: "start", Target: fmt.Sprint(i), Error: strings.Repeat("x", 100)})
		b.flush()
	}
	b.Close()
	for _, p := range []string{path, path + ".1", path + ".2"} {
		fi, err := os.Stat(p)
		if err != nil || fi.Size() > 400 || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatalf(".3: %v", err)
	}
	if l := readBrokerErrors(t, path); l[len(l)-1]["target"] != "19" {
		t.Fatalf("%v", l)
	}
}

func TestBrokerErrorsNeverBlockAndLogOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugins"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	b := NewBrokerErrors(filepath.Join(dir, "plugins", "broker-errors.jsonl"), func(f string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(f, a...))
		mu.Unlock()
	}, time.Now)
	start := time.Now()
	for i := 0; i < 10000; i++ {
		b.Report(BrokerError{Plugin: "p"})
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Report blocked: %v", d)
	}
	b.flush()
	b.Report(BrokerError{Plugin: "p"})
	b.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 1 || !strings.Contains(logs[0], "broker error report") {
		t.Fatalf("%q", logs)
	}
	var nb *BrokerErrors
	nb.Report(BrokerError{})
	nb.Close()
}

func TestBrokerErrorPathIsUnderPlugins(t *testing.T) {
	if p := BrokerErrorsPath("/var/lib/trinetra"); p != "/var/lib/trinetra/plugins/broker-errors.jsonl" {
		t.Fatal(p)
	}
}
