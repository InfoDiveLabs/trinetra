package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

// BrokerErrorsPath is the broker error report under stateDir.
func BrokerErrorsPath(stateDir string) string {
	return filepath.Join(stateDir, "plugins", "broker-errors.jsonl")
}

var (
	brokerErrMax   int64 = 1 << 20
	brokerErrKeep        = 2
	brokerErrQueue       = 256
)

// KillAttempt is one signal sent to a timed-out command, with the errno it gave.
type KillAttempt struct {
	AtMS   int64  `json:"at_ms"`
	Signal string `json:"signal"`
	To     string `json:"to"`
	Errno  string `json:"errno,omitempty"`
}

// ExecRecord is what the daemon saw of one Docker command.
type ExecRecord struct {
	Argv         []string      `json:"argv"`
	ExitCode     *int          `json:"exit_code,omitempty"`
	Signal       string        `json:"signal,omitempty"`
	ElapsedMS    int64         `json:"elapsed_ms"`
	Kills        []KillAttempt `json:"kill_attempts,omitempty"`
	LingerMS     int64         `json:"linger_ms,omitempty"`
	StillRunning bool          `json:"still_running,omitempty"`
	Stderr       string        `json:"stderr_tail"`
	Stdout       string        `json:"stdout_tail"`
}

// ExecTrace keeps the last Docker command a broker call ran.
type ExecTrace struct {
	mu  sync.Mutex
	rec ExecRecord
	set bool
}

type traceKey struct{}

// WithExecTrace returns ctx carrying a fresh trace.
func WithExecTrace(ctx context.Context) (context.Context, *ExecTrace) {
	t := &ExecTrace{}
	return context.WithValue(ctx, traceKey{}, t), t
}

// ExecTraceOf returns ctx's trace, or nil.
func ExecTraceOf(ctx context.Context) *ExecTrace {
	t, _ := ctx.Value(traceKey{}).(*ExecTrace)
	return t
}

// Set records r as the last command; a nil trace ignores it.
func (t *ExecTrace) Set(r ExecRecord) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.rec, t.set = r, true
	t.mu.Unlock()
}

// Last returns the last command recorded.
func (t *ExecTrace) Last() ExecRecord {
	if t == nil {
		return ExecRecord{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rec
}

// BrokerError is one line of the broker error report.
type BrokerError struct {
	Time       string `json:"time"`
	Plugin     string `json:"plugin"`
	Permission string `json:"permission"`
	Verb       string `json:"verb"`
	Target     string `json:"target"`
	Kind       string `json:"kind"`
	Error      string `json:"error"`
	TimeoutMS  int64  `json:"timeout_ms"`
	ExecRecord
}

// BrokerErrors appends broker Docker failures to a rotated JSONL file without ever blocking the caller; once closed, reports are written directly.
type BrokerErrors struct {
	path    string
	logf    func(string, ...any)
	now     func() time.Time
	mu      sync.Mutex
	wmu     sync.Mutex
	queue   []BrokerError
	dropped int
	running bool
	closed  bool
	logged  bool
	wg      sync.WaitGroup
}

// NewBrokerErrors returns a report writing to path.
func NewBrokerErrors(path string, logf func(string, ...any), now func() time.Time) *BrokerErrors {
	if now == nil {
		now = time.Now
	}
	return &BrokerErrors{path: path, logf: logf, now: now}
}

// Report queues e; when the queue is full e is counted as dropped.
func (b *BrokerErrors) Report(e BrokerError) {
	if b == nil {
		return
	}
	if e.Time == "" {
		e.Time = b.now().UTC().Format(time.RFC3339Nano)
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.writeLogged(e)
		return
	}
	defer b.mu.Unlock()
	if len(b.queue) >= brokerErrQueue {
		b.dropped++
		return
	}
	b.queue = append(b.queue, e)
	if !b.running {
		b.running = true
		b.wg.Add(1)
		safego.Once("plugins:brokererr", func(context.Context) { b.drain() })
	}
}

// Close writes what is queued; later reports are written synchronously.
func (b *BrokerErrors) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.wg.Wait()
}

func (b *BrokerErrors) flush() {
	if b != nil {
		b.wg.Wait()
	}
}

func (b *BrokerErrors) queueEmpty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue) == 0
}

type droppedLine struct {
	Kind string `json:"kind"`
	N    int    `json:"n"`
}

func (b *BrokerErrors) drain() {
	defer b.wg.Done()
	for {
		b.mu.Lock()
		q, n := b.queue, b.dropped
		b.queue, b.dropped = nil, 0
		if len(q) == 0 && n == 0 {
			b.running = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		if n > 0 {
			b.writeLogged(droppedLine{"dropped", n})
		}
		for _, e := range q {
			b.writeLogged(e)
		}
	}
}

func (b *BrokerErrors) writeLogged(v any) {
	b.wmu.Lock()
	err := b.write(v)
	b.wmu.Unlock()
	b.mu.Lock()
	first := err != nil && !b.logged
	if err != nil {
		b.logged = true
	}
	b.mu.Unlock()
	if first && b.logf != nil {
		b.logf("plugins: broker error report %s not written: %v", b.path, err)
	}
}

func (b *BrokerErrors) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	if fi, err := os.Lstat(b.path); err == nil && fi.Size()+int64(len(line)) > brokerErrMax {
		rotate(b.path, brokerErrKeep)
	}
	f, err := os.OpenFile(b.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	} else if fi.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	_, err = f.Write(line)
	return err
}

func rotate(path string, keep int) {
	_ = os.Remove(path + "." + strconv.Itoa(keep))
	for i := keep - 1; i >= 1; i-- {
		_ = os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
	}
	_ = os.Rename(path, path+".1")
}

// ErrSudoRefused marks a Docker command sudo refused to run.
var ErrSudoRefused = errors.New("sudo refused the Docker command")

type sudoRefusal string

func (s sudoRefusal) Error() string        { return string(s) }
func (s sudoRefusal) Is(target error) bool { return target == ErrSudoRefused }

// SudoRefusal returns an error with text msg that matches ErrSudoRefused.
func SudoRefusal(msg string) error { return sudoRefusal(msg) }

type composeCheckFailure interface{ ComposeCheckFailed() }

type checkFailed struct{ error }

func (checkFailed) ComposeCheckFailed() {}

func (c checkFailed) Unwrap() error { return c.error }

func failKind(ctx context.Context, raw error) string {
	var cf composeCheckFailure
	switch {
	case errors.As(raw, &cf):
		return "compose-check"
	case errors.Is(raw, ErrSudoRefused):
		return "sudo"
	case ctx.Err() == nil:
		return "exec"
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(context.Cause(ctx), errJobTimeout):
		return "timeout"
	}
	return "cancelled"
}

// brokerFail reports a broker Docker failure and returns the error to show, naming a command that outlived the wait.
func (h *Host) brokerFail(ctx context.Context, c Call, timeout time.Duration, raw, shown error, tr *ExecTrace) error {
	if raw == nil {
		return shown
	}
	if shown == nil {
		shown = raw
	}
	rec := tr.Last()
	if rec.StillRunning {
		h.d.Log.Warnf("plugins: %s %s %s %s: the Docker command %q was still running %dms after its timeout", c.Plugin, c.Perm, c.Verb, show(c.Target), strings.Join(rec.Argv, " "), rec.LingerMS)
		shown = fmt.Errorf("%w; the Docker command was still running when Trinetra stopped waiting", shown)
	}
	kind := failKind(ctx, raw)
	h.d.BrokerErrors.Report(BrokerError{Plugin: c.Plugin, Permission: string(c.Perm), Verb: c.Verb, Target: c.Target, Kind: kind,
		Error: shown.Error(), TimeoutMS: timeout.Milliseconds(), ExecRecord: rec})
	return shown
}
