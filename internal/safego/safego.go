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

// Go runs fn in a goroutine and applies the component's policy when it panics.
func Go(component string, fn func(ctx context.Context)) {
	c := cfg.Load()
	wg.Add(1)
	go func() {
		defer wg.Done()
		loop(c, component, fn)
	}()
}

// Once runs fn in a goroutine that reports a panic and ends.
func Once(component string, fn func(ctx context.Context)) {
	c := cfg.Load()
	wg.Add(1)
	go func() {
		defer wg.Done()
		if p, ok := call(c.Ctx, component, fn); ok {
			report(c, p)
		}
	}()
}

// Catch recovers and reports a panic, then calls after; defer it directly.
func Catch(component string, after func(v any)) {
	v := recover()
	if v == nil {
		return
	}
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

func loop(c *Config, component string, fn func(context.Context)) {
	delay := firstDelay
	var recent []time.Time
	for {
		p, ok := call(c.Ctx, component, fn)
		if !ok {
			return
		}
		report(c, p)
		if c.Policies[component] == Stop {
			stop(c, component, "component "+component+" stopped after a panic", p)
			return
		}
		now := c.Now()
		kept := recent[:0]
		for _, t := range recent {
			if now.Sub(t) < window {
				kept = append(kept, t)
			}
		}
		recent = append(kept, now)
		if len(recent) >= maxPanics {
			stop(c, component, "component "+component+" stopped after repeated panics", p)
			return
		}
		if c.Ctx.Err() != nil || !c.Sleep(c.Ctx, delay) {
			return
		}
		delay = min(delay*2, maxDelay)
	}
}

func call(ctx context.Context, component string, fn func(context.Context)) (p Panic, panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			p, panicked = capture(component, v), true
		}
	}()
	fn(ctx)
	return p, false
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
	safely("report", func() { c.Report(p) })
}

func stop(c *Config, component, title string, p Panic) {
	mu.Lock()
	first := !stopped[component]
	stopped[component] = true
	mu.Unlock()
	if first {
		safely("alert", func() { c.Alert(component, title, fmt.Sprint(p.Value)) })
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
