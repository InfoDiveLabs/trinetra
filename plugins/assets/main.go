// Command trinetra-plugin-assets is the Trinetra assets plugin: per-server notes, costs and renewal alerts.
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
	maxItems        = 200
	defaultWarnDays = 14
	defaultEvery    = time.Hour
)

type app struct {
	p     *pluginsdk.Plugin
	every time.Duration
	now   func() time.Time

	evalMu sync.Mutex
	mu     sync.Mutex
	items  []Item
	errs   []string
	warn   int
	raised map[string]bool

	kick     chan struct{}
	done     chan struct{}
	once     sync.Once
	stopOnce sync.Once
}

func newApp() *app {
	a := &app{
		p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), every: defaultEvery, now: time.Now, warn: defaultWarnDays,
		raised: map[string]bool{}, kick: make(chan struct{}, 1), done: make(chan struct{}),
	}
	a.p.OnConfig(a.apply)
	a.p.HandleValidateConfig(validateConfig)
	a.p.HandleSlot("assets", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		nodes, err := a.p.FleetNodes()
		note := ""
		if err != nil {
			note = err.Error()
			nodes = nil
		}
		a.mu.Lock()
		items, warn := append([]Item(nil), a.items...), a.warn
		a.mu.Unlock()
		return Page(items, nodes, note, a.now(), warn), nil
	})
	return a
}

type parsed struct {
	items []Item
	errs  []string
}

func parseLines(lines []string) parsed {
	var out parsed
	seen := map[string]int{}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		it, err := ParseItem(line)
		if err != nil {
			out.errs = append(out.errs, fmt.Sprintf("line %d %v", i+1, err))
			continue
		}
		if first, dup := seen[it.Slug]; dup {
			out.errs = append(out.errs, fmt.Sprintf("line %d: %q already used on line %d (names are compared as %q)", i+1, it.Name, first, it.Slug))
			continue
		}
		seen[it.Slug] = i + 1
		out.items = append(out.items, it)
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
	lines := cfg.Strings("items")
	errs := parseLines(lines).errs
	if len(lines) > maxItems {
		errs = append(errs, fmt.Sprintf("at most %d items", maxItems))
	}
	if len(errs) == 0 {
		return nil
	}
	return pluginsdk.FieldErrors{"items": joinErrs(errs)}
}

func (a *app) itemsCopy() []Item {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Item(nil), a.items...)
}

func (a *app) apply(cfg pluginsdk.Config) {
	p := parseLines(cfg.Strings("items"))
	if len(p.items) > maxItems {
		p.errs = append(p.errs, fmt.Sprintf("only the first %d items are used", maxItems))
		p.items = p.items[:maxItems]
	}
	warn := int(cfg.Int("warn_days"))
	if warn < 1 {
		warn = defaultWarnDays
	}
	a.mu.Lock()
	a.items, a.errs, a.warn = p.items, p.errs, warn
	a.mu.Unlock()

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

func alertKey(slug string) string { return "renewal." + slug + ".due" }

type due struct {
	title string
	body  string
}

func dueAlerts(items []Item, now time.Time, warn int) map[string]due {
	out := map[string]due{}
	for _, it := range items {
		if !it.HasRenewal() {
			continue
		}
		days := DaysUntil(it.Renews, now)
		if days > warn {
			continue
		}
		var title string
		switch {
		case days < 0:
			title = fmt.Sprintf("%s renewal is overdue by %d days", it.Name, -days)
		case days == 0:
			title = it.Name + " renews today"
		default:
			title = fmt.Sprintf("%s renews in %d days", it.Name, days)
		}
		body := "Renewal date " + it.Renews.Format("2006-01-02")
		if it.Provider != "" {
			body += ", provider " + it.Provider
		}
		if it.Cost != nil {
			body += ", cost " + it.Cost.String()
		}
		out[alertKey(it.Slug)] = due{title: title, body: body + "."}
	}
	return out
}

func (a *app) evaluate() {
	a.evalMu.Lock()
	defer a.evalMu.Unlock()
	a.mu.Lock()
	items, warn := append([]Item(nil), a.items...), a.warn
	a.mu.Unlock()

	want := dueAlerts(items, a.now(), warn)
	for key, d := range want {
		if a.raised[key] {
			continue
		}
		if err := a.p.RaiseAlert(key, "warning", d.title, d.body); err != nil {
			a.p.Logf("warn", "alert %s: %v", key, err)
			continue
		}
		a.raised[key] = true
	}
	for key := range a.raised {
		if _, still := want[key]; still {
			continue
		}
		if err := a.p.ResolveAlert(key, "renewal is no longer due"); err != nil {
			a.p.Logf("warn", "resolve %s: %v", key, err)
			continue
		}
		delete(a.raised, key)
	}
}

func (a *app) reportStatus() {
	a.mu.Lock()
	n, errs := len(a.items), a.errs
	a.mu.Unlock()
	state, msg := "ok", fmt.Sprintf("%d items", n)
	if len(errs) > 0 {
		state, msg = "degraded", msg+"; "+joinErrs(errs)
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
