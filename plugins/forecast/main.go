// Command trinetra-plugin-forecast is the Trinetra capacity forecasting plugin: days until disks, memory and ZFS pools fill.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	maxResources    = 100
	defaultWarnDays = 14
	every           = 15 * time.Minute
	resAuto         = 2
	hysteresis      = 1.1
)

// Resource names a forecast series and what it publishes.
type Resource struct {
	Label  string
	Metric string
	Name   string
}

// Row is the latest result for one resource.
type Row struct {
	Resource
	F   Forecast
	Err string
}

type app struct {
	p   *pluginsdk.Plugin
	now func() time.Time

	kick chan struct{}

	mu       sync.Mutex
	warnDays float64
	zfs      []string
	rows     []Row
	active   map[string]string
	skipped  int
	failed   []string
	snapErr  string
}

func newApp() *app {
	a := &app{
		p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), now: time.Now,
		kick: make(chan struct{}, 1), warnDays: defaultWarnDays, active: map[string]string{},
	}
	a.p.OnConfig(a.apply)
	a.p.HandleSlot("capacity", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return CapacityPage(a.snapshotRows(), a.warnDaysNow()), nil
	})
	a.p.HandleSlot("overview", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return Overview(a.snapshotRows(), a.warnDaysNow()), nil
	})
	return a
}

func (a *app) apply(cfg pluginsdk.Config) {
	warn := float64(cfg.Int("warn_days"))
	if warn < 1 {
		warn = defaultWarnDays
	}
	seen := map[string]bool{}
	var pools []string
	for _, p := range cfg.Strings("zfs_pools") {
		if p = strings.TrimSpace(p); p != "" && !strings.ContainsAny(p, ": \t") && !seen[p] {
			seen[p] = true
			pools = append(pools, p)
		}
	}
	a.mu.Lock()
	a.warnDays, a.zfs = warn, pools
	a.mu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *app) warnDaysNow() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.warnDays
}

func (a *app) snapshotRows() []Row {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Row(nil), a.rows...)
}

func (a *app) resources(mounts []string, pools []string) (list []Resource, skipped int) {
	sort.Strings(mounts)
	uniq := mounts[:0]
	for i, m := range mounts {
		if i == 0 || m != mounts[i-1] {
			uniq = append(uniq, m)
		}
	}
	ds := slugs(uniq)
	list = append(list, Resource{Label: "Memory", Metric: "mem", Name: "mem"})
	zs := slugs(pools)
	for _, p := range pools {
		list = append(list, Resource{Label: "ZFS pool " + p, Metric: "zfs:" + p + ":cap_pct", Name: "zfs." + zs[p]})
	}
	for _, m := range uniq {
		list = append(list, Resource{Label: "Disk " + m, Metric: "disk:" + m, Name: "disk." + ds[m]})
	}
	if len(list) > maxResources {
		skipped = len(list) - maxResources
		list = list[:maxResources]
	}
	return list, skipped
}

func (a *app) evaluate() {
	view, err := a.p.Snapshot()
	if err != nil {
		a.p.Logf("warn", "snapshot: %v", err)
		a.mu.Lock()
		a.snapErr = err.Error()
		a.mu.Unlock()
		a.reportStatus()
		return
	}
	var mounts []string
	for _, d := range view.Disks {
		if d.Mount != "" {
			mounts = append(mounts, d.Mount)
		}
	}
	a.mu.Lock()
	pools, warn := append([]string(nil), a.zfs...), a.warnDays
	a.mu.Unlock()
	list, skipped := a.resources(mounts, pools)

	now := a.now()
	from, to := now.Add(-window).Unix(), now.Unix()
	var rows []Row
	var failed []string
	metrics := map[string]float64{}
	live := map[string]bool{}
	for _, r := range list {
		live[r.Name+".filling"] = true
		pts, err := a.p.Series(r.Metric, from, to, resAuto)
		if err != nil {
			rows = append(rows, Row{Resource: r, Err: err.Error()})
			failed = append(failed, r.Label)
			continue
		}
		f := analyze(pts, now)
		rows = append(rows, Row{Resource: r, F: f})
		if f.State == stateFilling {
			metrics[r.Name+".days_to_full"] = f.Days
		}
		a.decide(r, f, warn)
	}
	a.dropGone(live)
	if len(metrics) > 0 {
		if _, err := a.p.Publish(0, metrics); err != nil {
			a.p.Logf("warn", "publish: %v", err)
		}
	}
	a.mu.Lock()
	a.rows, a.skipped, a.failed, a.snapErr = rows, skipped, failed, ""
	a.mu.Unlock()
	a.reportStatus()
}

func (a *app) decide(r Resource, f Forecast, warn float64) {
	key := r.Name + ".filling"
	a.mu.Lock()
	cur := a.active[key]
	a.mu.Unlock()
	if f.State == stateStale {
		return
	}
	sev := ""
	if f.State == stateFilling {
		switch {
		case f.Days <= critDays:
			sev = "critical"
		case f.Days <= warn, cur != "" && f.Days <= warn*hysteresis:
			sev = "warning"
			if cur == "critical" && f.Days <= critDays*hysteresis {
				sev = "critical"
			}
		}
	}
	switch {
	case sev == "" && cur != "":
		if err := a.p.ResolveAlert(key, r.Label+" is no longer on course to fill"); err != nil {
			a.p.Logf("warn", "resolve %s: %v", key, err)
			return
		}
		a.mu.Lock()
		delete(a.active, key)
		a.mu.Unlock()
	case sev != "" && sev != cur:
		if err := a.p.RaiseAlert(key, sev, r.Label+" is filling up", alertBody(r, f)); err != nil {
			a.p.Logf("warn", "alert %s: %v", key, err)
			return
		}
		a.mu.Lock()
		a.active[key] = sev
		a.mu.Unlock()
	}
}

func (a *app) dropGone(live map[string]bool) {
	a.mu.Lock()
	var gone []string
	for k := range a.active {
		if !live[k] {
			gone = append(gone, k)
		}
	}
	a.mu.Unlock()
	for _, k := range gone {
		if err := a.p.ResolveAlert(k, "resource is no longer monitored"); err != nil {
			a.p.Logf("warn", "resolve %s: %v", k, err)
			continue
		}
		a.mu.Lock()
		delete(a.active, k)
		a.mu.Unlock()
	}
}

func alertBody(r Resource, f Forecast) string {
	return fmt.Sprintf("%s is at %.1f%% and growing %.2f points per day. At this rate it is full in %s (around %s).",
		r.Label, f.Now, f.PerDay, daysText(f.Days), f.Full.UTC().Format("2006-01-02"))
}

func (a *app) reportStatus() {
	a.mu.Lock()
	n := 0
	for _, r := range a.rows {
		if r.F.State == stateFilling || r.F.State == stateSteady {
			n++
		}
	}
	state, msg := "ok", fmt.Sprintf("%d resources forecast", n)
	var notes []string
	if a.skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d resources not forecast: only the first %d are used.", a.skipped, maxResources))
	}
	if len(a.failed) > 0 {
		notes = append(notes, "could not read history for "+strings.Join(firstN(a.failed, 3), ", "))
	}
	if a.snapErr != "" {
		notes = append(notes, "could not read the host snapshot: "+a.snapErr)
	}
	if len(notes) > 0 {
		state, msg = "degraded", msg+"; "+strings.Join(notes, " ")
	}
	a.mu.Unlock()
	_ = a.p.ReportStatus(state, msg)
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(append([]string(nil), s[:n]...), fmt.Sprintf("and %d more", len(s)-n))
	}
	return s
}

func (a *app) run(ctx context.Context) error {
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-a.kick:
			}
			a.evaluate()
		}
	}()
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().run(ctx); err != nil {
		log.Fatal(err)
	}
}
