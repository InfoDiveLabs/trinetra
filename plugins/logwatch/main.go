// Command trinetra-plugin-logwatch is the Trinetra logwatch plugin: alerts on container log patterns.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	maxRules        = 50
	logLines        = 500
	maxPolled       = 40
	defaultPoll     = 30 * time.Second
	minPoll         = 10 * time.Second
	defaultQuiet    = 10 * time.Minute
	maxStatusErrors = 3
	firstPoll       = 2 * time.Second
)

type app struct {
	p      *pluginsdk.Plugin
	engine *Engine

	mu        sync.Mutex
	rules     []Rule
	lineErrs  []string
	poll      time.Duration
	pollErrs  []string
	polled    int
	lastPoll  time.Time
	lastCount map[string]int
}

func newApp() *app {
	a := &app{p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), engine: NewEngine(), poll: defaultPoll, lastCount: map[string]int{}}
	a.p.OnConfig(a.apply)
	a.p.HandleValidateConfig(validateConfig)
	a.p.HandleSlot("rules", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return RulesPage(a.snapshot()), nil
	})
	return a
}

type parsed struct {
	rules []Rule
	errs  []string
}

func parseLines(lines []string) parsed {
	var out parsed
	seen := map[string]int{}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		r, err := ParseRule(line)
		if err != nil {
			out.errs = append(out.errs, fmt.Sprintf("line %d %v", i+1, err))
			continue
		}
		if first, dup := seen[r.Name]; dup {
			out.errs = append(out.errs, fmt.Sprintf("line %d: rule %q already used on line %d", i+1, r.Name, first))
			continue
		}
		seen[r.Name] = i + 1
		out.rules = append(out.rules, r)
	}
	return out
}

func joinErrs(errs []string) string {
	const show = 3
	if len(errs) <= show {
		return strings.Join(errs, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(errs[:show], "; "), len(errs)-show)
}

func validateConfig(cfg pluginsdk.Config) pluginsdk.FieldErrors {
	lines := cfg.Strings("rules")
	errs := parseLines(lines).errs
	if len(lines) > maxRules {
		errs = append(errs, fmt.Sprintf("at most %d rules", maxRules))
	}
	if len(errs) == 0 {
		return nil
	}
	return pluginsdk.FieldErrors{"rules": joinErrs(errs)}
}

func (a *app) apply(cfg pluginsdk.Config) {
	p := parseLines(cfg.Strings("rules"))
	if len(p.rules) > maxRules {
		p.rules = p.rules[:maxRules]
	}
	quiet := cfg.Duration("quiet")
	if quiet <= 0 {
		quiet = defaultQuiet
	}
	poll := cfg.Duration("poll_interval")
	if poll < minPoll {
		poll = defaultPoll
	}
	a.mu.Lock()
	a.rules, a.lineErrs, a.poll = p.rules, p.errs, poll
	a.mu.Unlock()
	a.send(a.engine.SetRules(p.rules, quiet))
	a.reportStatus()
}

func (a *app) send(ops []Op) {
	for _, op := range ops {
		var err error
		if op.Resolve {
			err = a.p.ResolveAlert(op.Key, op.Body)
		} else {
			err = a.p.RaiseAlert(op.Key, op.Severity, op.Title, op.Body)
		}
		if err != nil {
			a.engine.Revert(op)
			a.p.Logf("warn", "alert %s: %v", op.Key, err)
		}
	}
}

// pollOnce reads the logs of every running container a rule wants and applies the rules.
func (a *app) pollOnce(now time.Time) {
	conts, err := a.p.Containers()
	if err != nil {
		a.setPoll(now, 0, []string{"list containers: " + err.Error()}, nil)
		return
	}
	keep := map[string]bool{}
	var errs []string
	polled := 0
	for _, c := range conts {
		if c.State != "running" || !a.engine.Wants(c.Name) {
			continue
		}
		if polled == maxPolled {
			errs = append(errs, fmt.Sprintf("only the first %d matching containers are read", maxPolled))
			break
		}
		keep[c.Name] = true
		polled++
		logs, err := a.p.ContainerLogs(c.Name, logLines)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", c.Name, err))
			continue
		}
		a.send(a.engine.Observe(c.Name, logs, now))
	}
	a.send(a.engine.Retain(keep))
	a.send(a.engine.Tick(now))
	counts := a.engine.TakeMatches()
	m := make(map[string]float64, len(counts))
	for n, v := range counts {
		m["rule."+n+".matches"] = float64(v)
	}
	if len(m) > 0 {
		if _, err := a.p.Publish(0, m); err != nil {
			a.p.Logf("warn", "publish: %v", err)
		}
	}
	a.setPoll(now, polled, errs, counts)
}

func (a *app) setPoll(now time.Time, polled int, errs []string, counts map[string]int) {
	a.mu.Lock()
	a.lastPoll, a.polled, a.pollErrs = now, polled, errs
	if counts != nil {
		a.lastCount = counts
	}
	a.mu.Unlock()
	a.reportStatus()
}

type view struct {
	rules    []Rule
	counts   map[string]int
	actives  []Active
	polled   int
	lastPoll time.Time
	notes    []string
}

func (a *app) snapshot() view {
	a.mu.Lock()
	v := view{rules: append([]Rule(nil), a.rules...), counts: map[string]int{}, polled: a.polled, lastPoll: a.lastPoll}
	for k, n := range a.lastCount {
		v.counts[k] = n
	}
	v.notes = append(append([]string(nil), a.lineErrs...), a.pollErrs...)
	a.mu.Unlock()
	v.actives = a.engine.Actives()
	return v
}

func (a *app) reportStatus() {
	v := a.snapshot()
	state, msg := "ok", fmt.Sprintf("%d rules, %d containers read", len(v.rules), v.polled)
	if len(v.notes) > 0 {
		state = "degraded"
		notes := v.notes
		if len(notes) > maxStatusErrors {
			notes = append(append([]string(nil), notes[:maxStatusErrors]...), fmt.Sprintf("and %d more", len(v.notes)-maxStatusErrors))
		}
		msg += "; " + strings.Join(notes, "; ")
	}
	_ = a.p.ReportStatus(state, msg)
}

func (a *app) interval() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.poll
}

func (a *app) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		wait := firstPoll
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
				a.pollOnce(time.Now())
				wait = a.interval()
			}
		}
	}()
	err := a.p.Run(ctx)
	cancel()
	<-loop
	return err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().run(ctx); err != nil {
		log.Fatal(err)
	}
}
