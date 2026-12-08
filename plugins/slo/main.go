// Command trinetra-plugin-slo is the Trinetra SLO plugin: availability objectives, error budgets and burn-rate alerts.
package main

import (
	"context"
	_ "embed"
	"errors"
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
	maxObjectives   = 50
	defaultEvery    = time.Minute
	longRefresh     = 10 * time.Minute
	recentSpan      = SlowLong
	resRaw          = 0
	resAuto         = 2
	budgetSeriesFmt = "%s.budget_remaining_pct"
	burnSeriesFmt   = "%s.burn_1h"
)

type objState struct {
	verdict Verdict
	err     string
	checked bool
	waiting bool
	chunk   time.Duration
	short   bool
	fast    bool
	slow    bool
	long    []pluginsdk.SeriesPoint
	longAt  time.Time
}

type app struct {
	p     *pluginsdk.Plugin
	every time.Duration
	now   func() time.Time

	evalMu sync.Mutex
	mu     sync.Mutex
	objs   []Objective
	errs   []string
	st     map[string]*objState

	kick     chan struct{}
	done     chan struct{}
	once     sync.Once
	stopOnce sync.Once
}

func newApp() *app {
	a := &app{
		p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), every: defaultEvery, now: time.Now,
		st: map[string]*objState{}, kick: make(chan struct{}, 1), done: make(chan struct{}),
	}
	a.p.OnConfig(a.apply)
	a.p.HandleValidateConfig(validateConfig)
	a.p.HandleSlot("objectives", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		objs, st, notes := a.snapshot()
		return ObjectivesPage(objs, st, notes), nil
	})
	return a
}

type parsed struct {
	objs []Objective
	errs []string
}

func parseLines(lines []string) parsed {
	var out parsed
	seen := map[string]int{}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		o, err := ParseObjective(line)
		if err != nil {
			out.errs = append(out.errs, fmt.Sprintf("line %d %v", i+1, err))
			continue
		}
		if first, dup := seen[o.Name]; dup {
			out.errs = append(out.errs, fmt.Sprintf("line %d: name %q already used on line %d", i+1, o.Name, first))
			continue
		}
		seen[o.Name] = i + 1
		out.objs = append(out.objs, o)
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
	lines := cfg.Strings("objectives")
	errs := parseLines(lines).errs
	if len(lines) > maxObjectives {
		errs = append(errs, fmt.Sprintf("at most %d objectives", maxObjectives))
	}
	if len(errs) == 0 {
		return nil
	}
	return pluginsdk.FieldErrors{"objectives": joinErrs(errs)}
}

func (a *app) apply(cfg pluginsdk.Config) {
	p := parseLines(cfg.Strings("objectives"))
	if len(p.objs) > maxObjectives {
		p.errs = append(p.errs, fmt.Sprintf("only the first %d objectives are used", maxObjectives))
		p.objs = p.objs[:maxObjectives]
	}
	a.evalMu.Lock()
	a.mu.Lock()
	live := map[string]bool{}
	for _, o := range p.objs {
		live[o.Name] = true
	}
	var ops []alertOp
	for name, s := range a.st {
		if live[name] {
			continue
		}
		ops = append(ops, a.drop(name, s)...)
		delete(a.st, name)
	}
	a.objs, a.errs = p.objs, p.errs
	a.mu.Unlock()
	a.send(ops)
	a.evalMu.Unlock()

	a.once.Do(func() { go a.loop() })
	select {
	case a.kick <- struct{}{}:
	default:
	}
	a.reportStatus()
}

func (a *app) loop() {
	t := time.NewTicker(a.every)
	defer t.Stop()
	for {
		select {
		case <-a.done:
			return
		case <-t.C:
		case <-a.kick:
		}
		a.evaluate()
	}
}

type alertOp struct {
	resolve  bool
	key      string
	severity string
	title    string
	body     string
	apply    func()
}

func fastKey(n string) string { return "slo." + n + ".fast_burn" }
func slowKey(n string) string { return "slo." + n + ".slow_burn" }

func (a *app) drop(name string, s *objState) []alertOp {
	var ops []alertOp
	if s.fast {
		ops = append(ops, alertOp{resolve: true, key: fastKey(name), body: "objective removed"})
	}
	if s.slow {
		ops = append(ops, alertOp{resolve: true, key: slowKey(name), body: "objective removed"})
	}
	return ops
}

func (a *app) release(name string, s *objState) []alertOp {
	set := func(cur *bool) func() { return func() { a.mu.Lock(); *cur = false; a.mu.Unlock() } }
	var ops []alertOp
	if s.fast {
		ops = append(ops, alertOp{resolve: true, key: fastKey(name), body: statusWaiting, apply: set(&s.fast)})
	}
	if s.slow {
		ops = append(ops, alertOp{resolve: true, key: slowKey(name), body: statusWaiting, apply: set(&s.slow)})
	}
	return ops
}

func (a *app) read(o Objective, s *objState, from, to int64, res int) ([]pluginsdk.SeriesPoint, error) {
	if o.Check != "" {
		var size time.Duration
		if res == resAuto {
			if size = s.chunk; size <= 0 {
				size = firstChunk
			}
		}
		pts, used, err := a.checkPoints(o.Check, from, to, res, size)
		if err == nil && res == resAuto && used > 0 {
			s.chunk = used
		}
		return pts, err
	}
	return a.p.Series(o.Series, from, to, res)
}

func (a *app) fetch(o Objective, now time.Time, s *objState) (recent []pluginsdk.SeriesPoint, long []pluginsdk.SeriesPoint, err error) {
	span := recentSpan
	if o.Window < span {
		span = o.Window
	}
	recent, err = a.read(o, s, now.Add(-span).Unix(), now.Unix(), resRaw)
	if err != nil {
		return nil, nil, err
	}
	if o.Window <= recentSpan {
		return recent, recent, nil
	}
	if s.long != nil && now.Sub(s.longAt) < longRefresh {
		return recent, s.long, nil
	}
	long, err = a.read(o, s, now.Add(-o.Window).Unix(), now.Unix(), resAuto)
	if err != nil {
		return nil, nil, err
	}
	s.long, s.longAt = long, now
	return recent, long, nil
}

func (a *app) evaluate() {
	a.evalMu.Lock()
	defer a.evalMu.Unlock()
	now := a.now()
	a.mu.Lock()
	objs := append([]Objective(nil), a.objs...)
	a.mu.Unlock()

	metrics := map[string]float64{}
	var ops []alertOp
	for _, o := range objs {
		a.mu.Lock()
		s := a.st[o.Name]
		if s == nil {
			s = &objState{}
			a.st[o.Name] = s
		}
		a.mu.Unlock()
		recent, long, err := a.fetch(o, now, s)
		a.mu.Lock()
		s.checked = true
		s.waiting = o.Check != "" && errors.Is(err, pluginsdk.ErrUnavailable)
		if s.waiting {
			s.err, s.short, s.verdict = "", false, Verdict{}
			a.mu.Unlock()
			a.p.Logf("info", "%s: %v", statusWaiting, err)
			ops = append(ops, a.release(o.Name, s)...)
			continue
		}
		if err != nil {
			s.err = err.Error()
			a.mu.Unlock()
			a.p.Logf("warn", "series %s: %v", o.Series, err)
			continue
		}
		s.err = ""
		v := Evaluate(o, long, recent, now)
		s.verdict = v
		s.short = o.Check != "" && shortHistory(long, o.Window, now)
		a.mu.Unlock()
		if v.HasBudget {
			metrics[fmt.Sprintf(budgetSeriesFmt, o.Name)] = v.Remaining
		}
		if v.HasBurn1h {
			metrics[fmt.Sprintf(burnSeriesFmt, o.Name)] = v.Burn1h
		}
		ops = append(ops, a.alertOps(o, s, v)...)
	}
	if len(metrics) > 0 {
		if _, err := a.p.Publish(0, metrics); err != nil {
			a.p.Logf("warn", "publish: %v", err)
		}
	}
	a.send(ops)
	a.reportStatus()
}

func (a *app) alertOps(o Objective, s *objState, v Verdict) []alertOp {
	var ops []alertOp
	flip := func(known, want bool, cur *bool, key, sev, title, body string) {
		if !known || want == *cur {
			return
		}
		set := func(b bool) func() { return func() { a.mu.Lock(); *cur = b; a.mu.Unlock() } }
		if want {
			ops = append(ops, alertOp{key: key, severity: sev, title: title, body: body, apply: set(true)})
		} else {
			ops = append(ops, alertOp{resolve: true, key: key, body: o.Name + " burn rate is back under the threshold", apply: set(false)})
		}
	}
	flip(v.KnownFast, v.Fast, &s.fast, fastKey(o.Name), "critical",
		o.Name+" is burning its error budget fast",
		fmt.Sprintf("%.1fx over 1h and 5m (alert above %.1fx; 2%% of a 30d budget per hour). Budget left over %s: %s.", v.Burn1h, FastBurn, windowText(o.Window), remainingText(v)))
	flip(v.KnownSlow, v.Slow, &s.slow, slowKey(o.Name), "warning",
		o.Name+" is burning its error budget steadily",
		fmt.Sprintf("%.1fx over 6h and 30m (alert above %.1fx; 5%% of a 30d budget per 6h). Budget left over %s: %s.", v.Burn6h, SlowBurn, windowText(o.Window), remainingText(v)))
	return ops
}

func remainingText(v Verdict) string {
	if !v.HasBudget {
		return "unknown"
	}
	return fmt.Sprintf("%.1f%%", v.Remaining)
}

func windowText(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

func (a *app) send(ops []alertOp) {
	for _, op := range ops {
		var err error
		if op.resolve {
			err = a.p.ResolveAlert(op.key, op.body)
		} else {
			err = a.p.RaiseAlert(op.key, op.severity, op.title, op.body)
		}
		if err != nil {
			a.p.Logf("warn", "alert %s: %v", op.key, err)
			continue
		}
		if op.apply != nil {
			op.apply()
		}
	}
}

// ObjState is the part of an objective's state the page shows.
type ObjState struct {
	Verdict Verdict
	Err     string
	Checked bool
	Waiting bool
	Short   bool
	Fast    bool
	Slow    bool
}

func (a *app) snapshot() ([]Objective, map[string]ObjState, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := make(map[string]ObjState, len(a.st))
	for n, s := range a.st {
		st[n] = ObjState{Verdict: s.verdict, Err: s.err, Checked: s.checked, Waiting: s.waiting, Short: s.short, Fast: s.fast, Slow: s.slow}
	}
	return append([]Objective(nil), a.objs...), st, append([]string(nil), a.errs...)
}

func (a *app) reportStatus() {
	objs, st, errs := a.snapshot()
	state, msg := "ok", fmt.Sprintf("%d objectives", len(objs))
	var problems []string
	var noData, failed, waiting, short []string
	for _, o := range objs {
		s := st[o.Name]
		switch {
		case s.Waiting:
			waiting = append(waiting, o.Name)
		case s.Err != "":
			failed = append(failed, o.Name)
		case s.Checked && !s.Verdict.HasBudget:
			noData = append(noData, o.Name)
		case s.Short:
			short = append(short, o.Name)
		}
	}
	if len(failed) > 0 {
		problems = append(problems, "series read failed for "+strings.Join(failed, ", "))
	}
	if len(waiting) > 0 {
		problems = append(problems, statusWaiting+" for "+strings.Join(waiting, ", "))
	}
	if len(short) > 0 {
		problems = append(problems, statusShort+" for "+strings.Join(short, ", "))
	}
	if len(noData) > 0 {
		problems = append(problems, "no data yet for "+strings.Join(noData, ", "))
	}
	if len(errs) > 0 {
		problems = append(problems, joinErrs(errs))
	}
	if len(problems) > 0 {
		state, msg = "degraded", msg+"; "+strings.Join(problems, "; ")
	}
	_ = a.p.ReportStatus(state, msg)
}

func (a *app) stop() { a.stopOnce.Do(func() { close(a.done) }) }

func (a *app) run(ctx context.Context) error {
	defer a.stop()
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().run(ctx); err != nil {
		log.Fatal(err)
	}
}
