// Command trinetra-plugin-noise is the Trinetra noise plugin: it finds noisy and flapping alerts in the last 7 days and suggests how to quiet them.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	windowSec     = 7 * 24 * 3600
	recomputeEach = 15 * time.Minute
	firstRun      = 3 * time.Second
)

type result struct {
	at        time.Time
	stats     []Stat
	events    int
	truncated bool
	oldest    int64
	loaded    bool
}

type app struct {
	p   *pluginsdk.Plugin
	now func() time.Time
	loc *time.Location

	mu      sync.Mutex
	res     result
	problem string
}

func newApp() *app {
	a := &app{p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), now: time.Now, loc: time.Local}
	a.p.HandleSlot("noise", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		a.mu.Lock()
		res, problem := a.res, a.problem
		a.mu.Unlock()
		return NoisePage(res, problem, a.loc), nil
	})
	return a
}

// recompute reads the last 7 days of alert history and replaces the results; on an error the previous results stay and the status turns degraded.
func (a *app) recompute() {
	now := a.now()
	from := now.Unix() - windowSec
	recs, oldest, truncated, err := fetchHistory(a.p.AlertHistory, from, now.Unix())
	if err != nil {
		a.mu.Lock()
		a.problem = "could not read alert history: " + err.Error()
		a.mu.Unlock()
		_ = a.p.ReportStatus("degraded", a.problem)
		return
	}
	stats := Analyze(recs, a.loc)
	a.mu.Lock()
	a.res = result{at: now, stats: stats, events: len(recs), truncated: truncated, oldest: oldest, loaded: true}
	a.problem = ""
	a.mu.Unlock()
	msg := fmt.Sprintf("%d alerts seen in the last 7 days", len(stats))
	if truncated {
		_ = a.p.ReportStatus("degraded", msg+"; history was cut off at "+fmt.Sprint(maxPages*pageSize)+" events")
		return
	}
	_ = a.p.ReportStatus("ok", msg)
}

func (a *app) loop(ctx context.Context) {
	t := time.NewTimer(firstRun)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.recompute()
			t.Reset(recomputeEach)
		}
	}
}

func (a *app) run(ctx context.Context) error {
	go a.loop(ctx)
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().run(ctx); err != nil {
		log.Fatal(err)
	}
}
