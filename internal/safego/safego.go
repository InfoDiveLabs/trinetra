// Package safego runs goroutines under a recover with a restart or stop policy per component.
package safego

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

// Policy is what Go does after a panic.
type Policy int

const (
	// Restart runs the function again after a backoff, until five panics in ten minutes stop it.
	Restart Policy = iota
	// Stop keeps the component down after its first panic.
	Stop
)

const (
	firstDelay = time.Second
	maxDelay   = 5 * time.Minute
	window     = 10 * time.Minute
	maxPanics  = 5
)

// Panic is one recovered panic.
type Panic struct {
	Component string
	Value     any
	Stack     []byte
	Frame     string
}

// Config wires safego to the daemon.
type Config struct {
	Ctx      context.Context
	Report   func(Panic)
	Alert    func(component, title, detail string)
	Policies map[string]Policy
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) bool
}

var (
	cfg     atomic.Pointer[Config]
	inited  atomic.Bool
	stderr  io.Writer = os.Stderr
	mu      sync.Mutex
	stopped = map[string]bool{}
	refused = map[string]bool{}
	wg      sync.WaitGroup
	self    = pkgPrefix()
)

func init() { cfg.Store(defaults(Config{})) }

func defaults(c Config) *Config {
	if c.Ctx == nil {
		c.Ctx = context.Background()
	}
	if c.Report == nil {
		c.Report = reportStderr
	}
	if c.Alert == nil {
		c.Alert = func(string, string, string) {}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = sleep
	}
	pol := make(map[string]Policy, len(c.Policies))
	for k, v := range c.Policies {
		pol[k] = v
	}
	c.Policies = pol
	return &c
}

// Init sets the configuration once per process; a second call panics.
func Init(c Config) {
	if !inited.CompareAndSwap(false, true) {
		panic("safego: Init called twice")
	}
	cfg.Store(defaults(c))
}

// Go runs fn in a goroutine and applies the component's policy when it panics; each loop needs its own component name.
func Go(component string, fn func(ctx context.Context)) {
	l := &loop{c: cfg.Load(), component: component, fn: fn, delay: firstDelay}
	start(l)
}

// Once runs fn in a goroutine that reports a panic and ends.
func Once(component string, fn func(ctx context.Context)) {
	c := cfg.Load()
	wg.Add(1)
	go func() {
		defer wg.Done()
		if p, ok, _ := call(c.Ctx, component, fn); ok {
			report(c, p)
		}
	}()
}

// Catch recovers and reports a panic, then calls after; defer it directly.
func Catch(component string, after func(v any)) {
	if v := recover(); v != nil {
		caught(component, v, after)
	}
}

// CatchUnless is Catch for values pass does not match; a matched value panics again unreported.
func CatchUnless(component string, pass func(v any) bool, after func(v any)) {
	v := recover()
	if v == nil {
		return
	}
	if pass(v) {
		panic(v)
	}
	caught(component, v, after)
}

func caught(component string, v any, after func(v any)) {
	report(cfg.Load(), capture(component, v))
	if after != nil {
		after(v)
	}
}

// Stopped returns the components stopped by a panic, sorted.
func Stopped() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, 0, len(stopped))
	for k := range stopped {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type loop struct {
	c         *Config
	component string
	fn        func(context.Context)
	delay     time.Duration
	recent    []time.Time
	inFn      bool
}

func start(l *loop) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		l.run()
	}()
}

func (l *loop) run() {
	defer func() {
		if l.inFn {
			l.inFn = false
			if l.exited() {
				start(l)
			}
		}
	}()
	for {
		if refuse(l.component) {
			return
		}
		l.inFn = true
		p, panicked, returned := call(l.c.Ctx, l.component, l.fn)
		l.inFn = false
		switch {
		case panicked:
			report(l.c, p)
			if !l.after(p.Value) {
				return
			}
		case returned:
			return
		default:
			if !l.exited() {
				return
			}
		}
	}
}

func (l *loop) exited() bool {
	logf(errlog.For(l.component).Errorf, "component %s exited unexpectedly", l.component)
	return l.after("exited unexpectedly")
}

func (l *loop) after(v any) bool {
	if l.c.Policies[l.component] == Stop {
		stop(l.c, l.component, "component "+l.component+" stopped after a panic", v)
		return false
	}
	now := l.c.Now()
	kept := l.recent[:0]
	for _, t := range l.recent {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	l.recent = append(kept, now)
	if len(l.recent) >= maxPanics {
		stop(l.c, l.component, "component "+l.component+" stopped after repeated panics", v)
		return false
	}
	if l.c.Ctx.Err() != nil || !l.c.Sleep(l.c.Ctx, l.delay) {
		return false
	}
	l.delay = min(l.delay*2, maxDelay)
	return true
}

func refuse(component string) bool {
	mu.Lock()
	is, first := stopped[component], !refused[component]
	if is {
		refused[component] = true
	}
	mu.Unlock()
	if is && first {
		logf(errlog.For(component).Warnf, "component %s is stopped; not starting", component)
	}
	return is
}

func logf(f func(string, ...any), format string, args ...any) {
	safely("log", func() { f(format, args...) })
}

func call(ctx context.Context, component string, fn func(context.Context)) (p Panic, panicked, returned bool) {
	defer func() {
		if v := recover(); v != nil {
			p, panicked = capture(component, v), true
		}
	}()
	fn(ctx)
	return p, false, true
}

func capture(component string, v any) Panic {
	return Panic{Component: component, Value: v, Stack: debug.Stack(), Frame: frame()}
}

func frame() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if f.Function != "" && !strings.HasPrefix(f.Function, "runtime.") && !strings.HasPrefix(f.Function, "runtime/") && !strings.HasPrefix(f.Function, self) {
			return f.Function
		}
		if !more {
			return ""
		}
	}
}

func pkgPrefix() string {
	pc, _, _, _ := runtime.Caller(0)
	name := runtime.FuncForPC(pc).Name()
	slash := strings.LastIndex(name, "/")
	return name[:slash+strings.Index(name[slash:], ".")+1]
}

func report(c *Config, p Panic) {
	defer func() {
		if v := recover(); v != nil {
			reportStderr(p)
			fmt.Fprintf(stderr, "safego: panic in report: %v\n", v)
		}
	}()
	c.Report(p)
}

func stop(c *Config, component, title string, v any) {
	mu.Lock()
	first := !stopped[component]
	stopped[component] = true
	mu.Unlock()
	if first {
		safely("alert", func() { c.Alert(component, title, fmt.Sprint(v)) })
	}
}

func safely(what string, f func()) {
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintf(stderr, "safego: panic in %s: %v\n", what, v)
		}
	}()
	f()
}

func reportStderr(p Panic) {
	fmt.Fprintf(stderr, "panic in %s: %v\n%s", p.Component, p.Value, p.Stack)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
