package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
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

// BrokerError is one broker failure as the journal records it.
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

// Record returns e as a journal record; argv, output and Docker's error text appear only in the argv and tail fields, redacted.
func (e BrokerError) Record() errlog.Record {
	component := "broker:" + e.Permission
	f := map[string]string{}
	put := func(k, v string) {
		if v != "" {
			f[k] = v
		}
	}
	num := func(k string, n int64) {
		if n != 0 {
			f[k] = strconv.FormatInt(n, 10)
		}
	}
	put("plugin", e.Plugin)
	put("verb", e.Verb)
	put("target", e.Target)
	put("kind", e.Kind)
	num("timeout_ms", e.TimeoutMS)
	put("argv", errlog.RedactSecrets(strings.Join(e.Argv, " ")))
	if e.ExitCode != nil {
		f["exit_code"] = strconv.Itoa(*e.ExitCode)
	}
	put("signal", e.Signal)
	num("elapsed_ms", e.ElapsedMS)
	if len(e.Kills) > 0 {
		if b, err := json.Marshal(e.Kills); err == nil {
			f["kill_attempts"] = string(b)
		}
	}
	num("linger_ms", e.LingerMS)
	if e.StillRunning {
		f["still_running"] = "true"
	}
	stderr := e.Stderr
	if stderr == "" {
		stderr = e.Error
	}
	put("stderr_tail", errlog.RedactSecrets(stderr))
	put("stdout_tail", errlog.RedactSecrets(e.Stdout))
	return errlog.Record{Time: e.Time, Level: errlog.LevelError, Component: component, Msg: e.summary(),
		ErrID: errlog.ErrID(component, e.Verb+" "+e.Kind, ""), Fields: f}
}

func (e BrokerError) summary() string {
	var b strings.Builder
	b.WriteString(e.Permission)
	for _, w := range []string{e.Verb, e.Target} {
		if w != "" {
			b.WriteString(" " + w)
		}
	}
	b.WriteString(" failed: " + e.Kind)
	if e.ExitCode != nil {
		b.WriteString(", exit " + strconv.Itoa(*e.ExitCode))
	}
	if e.Signal != "" {
		b.WriteString(", signal " + e.Signal)
	}
	return errlog.RedactSecrets(b.String())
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

// brokerFail journals a broker Docker failure and returns the error to show, naming a command that outlived the wait.
func (h *Host) brokerFail(ctx context.Context, c Call, timeout time.Duration, raw, shown error, tr *ExecTrace) error {
	if raw == nil {
		return shown
	}
	if shown == nil {
		shown = raw
	}
	rec := tr.Last()
	if rec.StillRunning {
		h.d.Log.Infof("plugins: %s %s %s %s: the Docker command %q was still running %dms after its timeout", c.Plugin, c.Perm, c.Verb, show(c.Target), strings.Join(rec.Argv, " "), rec.LingerMS)
		shown = fmt.Errorf("%w; the Docker command was still running when Trinetra stopped waiting", shown)
	}
	kind := failKind(ctx, raw)
	if h.d.Errors != nil {
		h.d.Errors.Write(BrokerError{Plugin: c.Plugin, Permission: string(c.Perm), Verb: c.Verb, Target: c.Target, Kind: kind,
			Error: shown.Error(), TimeoutMS: timeout.Milliseconds(), ExecRecord: rec}.Record())
	}
	return shown
}
