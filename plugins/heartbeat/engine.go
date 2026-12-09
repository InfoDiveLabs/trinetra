package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const (
	maxOutput   = 10 << 10
	alertOutput = 2000
)

// PingKind is what a check-in reports.
type PingKind int

// Check-in kinds.
const (
	PingSuccess PingKind = iota
	PingStart
	PingFail
)

// Sink is the host surface the engine drives; *pluginsdk.Plugin satisfies it.
type Sink interface {
	Publish(ts int64, metrics map[string]float64) (pluginsdk.PublishResponse, error)
	RaiseAlert(key, severity, title, body string) error
	ResolveAlert(key, body string) error
	Logf(level, format string, args ...any)
}

type checkState struct {
	Created      time.Time `json:"created"`
	LastPing     time.Time `json:"last_ping,omitempty"`
	LastSuccess  time.Time `json:"last_success,omitempty"`
	LastStart    time.Time `json:"last_start,omitempty"`
	Output       string    `json:"output,omitempty"`
	Exit         int       `json:"exit,omitempty"`
	Failed       bool      `json:"failed,omitempty"`
	LateRaised   bool      `json:"late_raised,omitempty"`
	FailedRaised bool      `json:"failed_raised,omitempty"`
}

type stateFile struct {
	Checks map[string]*checkState `json:"checks"`
}

type tokenEntry struct{ token, name string }

// Row is one check as shown on the page.
type Row struct {
	Name, Schedule, Status, Output, Token string
	LastPing, LastSuccess                 time.Time
	Exit                                  int
}

// Engine tracks check-ins, raises late and failed alerts and persists its state.
type Engine struct {
	sink Sink
	now  func() time.Time
	path string

	mu      sync.Mutex
	checks  []Check
	state   map[string]*checkState
	tokens  []tokenEntry
	saveErr string
}

// NewEngine returns an engine that persists to path ("" keeps state in memory only) and restores any saved state.
func NewEngine(sink Sink, now func() time.Time, path string) *Engine {
	e := &Engine{sink: sink, now: now, path: path, state: map[string]*checkState{}}
	e.load()
	return e
}

func (e *Engine) load() {
	if e.path == "" {
		return
	}
	b, err := os.ReadFile(e.path)
	if err != nil {
		return
	}
	var f stateFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	for name, s := range f.Checks {
		if s != nil {
			e.state[name] = s
		}
	}
}

func (e *Engine) saveLocked() {
	if e.path == "" {
		return
	}
	err := e.write()
	if err != nil {
		e.saveErr = err.Error()
		return
	}
	e.saveErr = ""
}

func (e *Engine) write() error {
	b, err := json.Marshal(stateFile{Checks: e.state})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.path), 0o700); err != nil {
		return err
	}
	tmp := e.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, e.path)
}

// SaveError is the last error persisting state, or "".
func (e *Engine) SaveError() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.saveErr
}

type op struct {
	key, severity, title, body string
	resolve                    bool
	name                       string
	failedAlert                bool
}

func lateKey(name string) string   { return "check." + name + ".late" }
func failedKey(name string) string { return "check." + name + ".failed" }

// Apply replaces the configured checks; state of removed checks is dropped and their alerts resolved.
func (e *Engine) Apply(checks []Check, secret string) {
	now := e.now()
	e.mu.Lock()
	e.checks = append([]Check(nil), checks...)
	e.tokens = e.tokens[:0]
	keep := map[string]bool{}
	for _, c := range checks {
		keep[c.Name] = true
		e.tokens = append(e.tokens, tokenEntry{Token(secret, c.Name), c.Name})
		if e.state[c.Name] == nil {
			e.state[c.Name] = &checkState{Created: now}
		}
	}
	var ops []op
	for name, s := range e.state {
		if keep[name] {
			continue
		}
		if s.LateRaised {
			ops = append(ops, op{key: lateKey(name), resolve: true, body: "check removed"})
		}
		if s.FailedRaised {
			ops = append(ops, op{key: failedKey(name), resolve: true, body: "check removed"})
		}
		delete(e.state, name)
	}
	e.saveLocked()
	e.mu.Unlock()
	e.send(ops)
}

func (e *Engine) lookupLocked(token string) (string, bool) {
	name, found := "", 0
	for _, t := range e.tokens {
		if subtle.ConstantTimeCompare([]byte(t.token), []byte(token)) == 1 {
			name, found = t.name, 1
		}
	}
	return name, found == 1
}

func cleanOutput(s string) string {
	if len(s) > maxOutput {
		s = s[:maxOutput]
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= ' ' && r != 0x7f {
			return r
		}
		return -1
	}, s)
	return s
}

// Ping records a check-in for the check owning token; it reports false for an unknown token.
func (e *Engine) Ping(token string, kind PingKind, exit int, output string) bool {
	now := e.now()
	e.mu.Lock()
	name, ok := e.lookupLocked(token)
	if !ok {
		e.mu.Unlock()
		return false
	}
	s := e.state[name]
	s.LastPing = now
	if kind == PingFail && exit == 0 {
		exit = 1
	}
	if kind == PingSuccess && exit != 0 {
		kind = PingFail
	}
	metrics := map[string]float64{}
	var ops []op
	switch kind {
	case PingStart:
		s.LastStart = now
	case PingFail:
		s.Output, s.Exit, s.Failed, s.LastStart = cleanOutput(output), exit, true, time.Time{}
		metrics["check."+name+".up"] = 0
		if !s.FailedRaised {
			s.FailedRaised = true
			ops = append(ops, op{key: failedKey(name), severity: "critical", name: name, failedAlert: true,
				title: fmt.Sprintf("Check %s failed (exit %d)", name, exit), body: alertBody(s.Output, "reported failure")})
		}
	default:
		if !s.LastStart.IsZero() {
			metrics["check."+name+".duration_s"] = now.Sub(s.LastStart).Seconds()
		}
		s.LastSuccess, s.LastStart, s.Failed, s.Exit = now, time.Time{}, false, 0
		s.Output = cleanOutput(output)
		metrics["check."+name+".up"] = 1
		if s.FailedRaised {
			s.FailedRaised = false
			ops = append(ops, op{key: failedKey(name), resolve: true, body: "check reported success"})
		}
		if s.LateRaised {
			s.LateRaised = false
			ops = append(ops, op{key: lateKey(name), resolve: true, body: "check reported success"})
		}
	}
	e.saveLocked()
	e.mu.Unlock()
	if len(metrics) > 0 {
		e.publish(metrics)
	}
	e.send(ops)
	return true
}

func alertBody(output, fallback string) string {
	output = strings.TrimSpace(output)
	if output == "" {
		return fallback
	}
	if len(output) > alertOutput {
		output = output[:alertOutput]
		output = strings.ToValidUTF8(output, "") + "..."
	}
	return output
}

func (e *Engine) lateLocked(c Check, s *checkState, now time.Time) bool {
	base := s.LastSuccess
	if base.IsZero() {
		base = s.Created
	}
	due := c.Due(base)
	return !due.IsZero() && now.After(due.Add(c.Grace))
}

func (e *Engine) statusLocked(c Check, s *checkState, now time.Time) string {
	switch {
	case s.Failed:
		return "failed"
	case e.lateLocked(c, s, now):
		return "late"
	case s.LastSuccess.IsZero():
		return "new"
	}
	return "up"
}

// Evaluate raises or resolves late alerts and publishes each check's up series.
func (e *Engine) Evaluate() {
	now := e.now()
	e.mu.Lock()
	var ops []op
	metrics := map[string]float64{}
	changed := false
	for _, c := range e.checks {
		s := e.state[c.Name]
		if s == nil {
			continue
		}
		late := e.lateLocked(c, s, now)
		switch {
		case late && !s.LateRaised:
			s.LateRaised, changed = true, true
			ops = append(ops, op{key: lateKey(c.Name), severity: "warning", name: c.Name,
				title: fmt.Sprintf("Check %s is late", c.Name), body: lateBody(c, s)})
		case !late && s.LateRaised:
			s.LateRaised, changed = false, true
			ops = append(ops, op{key: lateKey(c.Name), resolve: true, body: "check is on schedule again"})
		}
		if st := e.statusLocked(c, s, now); st != "new" {
			v := 0.0
			if st == "up" {
				v = 1
			}
			metrics["check."+c.Name+".up"] = v
		}
	}
	if changed {
		e.saveLocked()
	}
	e.mu.Unlock()
	if len(metrics) > 0 {
		e.publish(metrics)
	}
	e.send(ops)
}

func lateBody(c Check, s *checkState) string {
	if s.LastSuccess.IsZero() {
		return fmt.Sprintf("No check-in yet (%s, grace %s).", c.Schedule(), c.Grace)
	}
	return fmt.Sprintf("Last success %s (%s, grace %s).", s.LastSuccess.UTC().Format(time.RFC3339), c.Schedule(), c.Grace)
}

func (e *Engine) publish(m map[string]float64) {
	if _, err := e.sink.Publish(0, m); err != nil {
		e.sink.Logf("warn", "publish: %v", err)
	}
}

func (e *Engine) send(ops []op) {
	for _, o := range ops {
		var err error
		if o.resolve {
			err = e.sink.ResolveAlert(o.key, o.body)
		} else {
			err = e.sink.RaiseAlert(o.key, o.severity, o.title, o.body)
		}
		if err != nil {
			e.sink.Logf("warn", "alert %s: %v", o.key, err)
			if !o.resolve {
				e.revert(o)
			}
		}
	}
}

func (e *Engine) revert(o op) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.state[o.name]; s != nil {
		if o.failedAlert {
			s.FailedRaised = false
		} else {
			s.LateRaised = false
		}
		e.saveLocked()
	}
}

// Rows returns the checks in configured order with their current status.
func (e *Engine) Rows() []Row {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	rows := make([]Row, 0, len(e.checks))
	for _, c := range e.checks {
		s := e.state[c.Name]
		if s == nil {
			continue
		}
		var tok string
		for _, t := range e.tokens {
			if t.name == c.Name {
				tok = t.token
			}
		}
		rows = append(rows, Row{Name: c.Name, Schedule: c.Schedule(), Status: e.statusLocked(c, s, now), Output: s.Output,
			Token: tok, LastPing: s.LastPing, LastSuccess: s.LastSuccess, Exit: s.Exit})
	}
	return rows
}
