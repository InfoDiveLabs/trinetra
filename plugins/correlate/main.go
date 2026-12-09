// Command trinetra-plugin-correlate is the Trinetra correlate plugin: when an alert fires it reports which local series moved around that time.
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
	pollInterval    = 30 * time.Second
	firstPoll       = 3 * time.Second
	maxPending      = 100
	reportsPerMin   = 2
	eventSlackSec   = 60
	maxEvents       = 500
	maxReportEvents = 20
	shownReports    = 8
	dataDirEnv      = "TRINETRA_PLUGIN_DATA_DIR"
	notifyGap       = time.Minute
	notifyPerHour   = 6
	maxNotifyQueue  = 50
)

type pendingAlert struct {
	alert pluginsdk.AlertRecord
	due   int64
}

type app struct {
	p       *pluginsdk.Plugin
	reports *ReportStore
	now     func() time.Time

	mu       sync.Mutex
	seeded   bool
	seen     map[string]bool
	pending  []pendingAlert
	states   map[string]string
	events   []ContainerEvent
	stamps   []time.Time
	problems map[string]string
	lastMsg  string

	notifyOn   bool
	notifyQ    []Report
	notifySent []time.Time
	send       func(title, body, severity string) error
}

func newApp(dir string) *app {
	a := &app{
		p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), now: time.Now,
		seen: map[string]bool{}, problems: map[string]string{},
	}
	a.send = a.p.Notify
	a.p.OnConfig(func(c pluginsdk.Config) { a.setNotify(c.Bool("notify")) })
	rs, err := OpenReports(dir)
	a.reports = rs
	if err != nil {
		a.problems["store"] = err.Error()
	}
	a.p.HandleSlot("reports", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return ReportsPage(a.reports.All(), a.notes()), nil
	})
	return a
}

func alertID(r pluginsdk.AlertRecord) string { return fmt.Sprintf("%s@%d", r.Key, r.Time) }

func (a *app) setProblem(kind string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		delete(a.problems, kind)
		return
	}
	a.problems[kind] = fmt.Sprintf("%s: %v", kind, err)
}

func (a *app) notes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, k := range sortedKeys(a.problems) {
		out = append(out, a.problems[k])
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *app) reportStatus() {
	a.mu.Lock()
	state, msg := "ok", fmt.Sprintf("%d reports, %d waiting", len(a.reports.All()), len(a.pending))
	if len(a.problems) > 0 {
		var parts []string
		for _, k := range sortedKeys(a.problems) {
			parts = append(parts, a.problems[k])
		}
		state, msg = "degraded", msg+"; "+strings.Join(parts, "; ")
	}
	changed := state+msg != a.lastMsg
	a.lastMsg = state + msg
	a.mu.Unlock()
	if changed {
		_ = a.p.ReportStatus(state, msg)
	}
}

// observeContainers records state changes since the previous successful poll.
func (a *app) observeContainers(cs []pluginsdk.ContainerView, now int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := make(map[string]string, len(cs))
	for _, c := range cs {
		cur[c.Name] = c.State
	}
	if a.states != nil {
		for _, name := range sortedKeys(cur) {
			old, was := a.states[name]
			switch {
			case !was:
				a.addEvent(name, now, "appeared ("+cur[name]+")")
			case old != cur[name] && cur[name] == "running":
				a.addEvent(name, now, "started again (was "+old+")")
			case old != cur[name]:
				a.addEvent(name, now, "state "+old+" to "+cur[name])
			}
		}
		for _, name := range sortedKeys(a.states) {
			if _, ok := cur[name]; !ok {
				a.addEvent(name, now, "removed")
			}
		}
	}
	a.states = cur
	cutoff := now - baselineSec - beforeSec
	keep := a.events[:0]
	for _, e := range a.events {
		if e.At >= cutoff {
			keep = append(keep, e)
		}
	}
	a.events = keep
}

func (a *app) addEvent(name string, at int64, what string) {
	a.events = append(a.events, ContainerEvent{Name: name, At: at, What: what})
	if len(a.events) > maxEvents {
		a.events = a.events[len(a.events)-maxEvents:]
	}
}

func (a *app) eventsAround(fire int64) []ContainerEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []ContainerEvent
	for _, e := range a.events {
		if e.At >= fire-beforeSec && e.At <= fire+afterSec+eventSlackSec {
			out = append(out, e)
		}
	}
	if len(out) > maxReportEvents {
		out = out[len(out)-maxReportEvents:]
	}
	return out
}

func (a *app) takeBudget(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	keep := a.stamps[:0]
	for _, s := range a.stamps {
		if now.Sub(s) < time.Minute {
			keep = append(keep, s)
		}
	}
	a.stamps = keep
	if len(a.stamps) >= reportsPerMin {
		return false
	}
	a.stamps = append(a.stamps, now)
	return true
}

func (a *app) refundBudget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n := len(a.stamps); n > 0 {
		a.stamps = a.stamps[:n-1]
	}
}

// poll looks for new alerts, tracks container states and builds the reports that are due.
func (a *app) poll() {
	now := a.now()
	alerts, err := a.p.ActiveAlerts()
	a.setProblem("alerts", err)
	if err == nil {
		a.enqueue(alerts, now)
	}
	cs, cerr := a.p.Containers()
	a.setProblem("containers", cerr)
	if cerr == nil {
		a.observeContainers(cs, now.Unix())
	}
	a.process(now)
	a.flushNotify(now)
	a.reportStatus()
}

func (a *app) enqueue(alerts []pluginsdk.AlertRecord, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := map[string]bool{}
	for _, r := range alerts {
		id := alertID(r)
		cur[id] = true
		if a.seen[id] {
			continue
		}
		a.seen[id] = true
		if !a.seeded || a.reports.Has(r.Key, r.Time) {
			continue
		}
		if r.Time == 0 {
			r.Time = now.Unix()
		}
		if len(a.pending) >= maxPending {
			a.pending = a.pending[1:]
		}
		a.pending = append(a.pending, pendingAlert{alert: r, due: r.Time + afterSec})
	}
	for id := range a.seen {
		if !cur[id] {
			delete(a.seen, id)
		}
	}
	a.seeded = true
}

func (a *app) process(now time.Time) {
	for {
		a.mu.Lock()
		idx := -1
		for i, pa := range a.pending {
			if pa.due <= now.Unix() {
				idx = i
				break
			}
		}
		var pa pendingAlert
		if idx >= 0 {
			pa = a.pending[idx]
		}
		a.mu.Unlock()
		if idx < 0 || !a.takeBudget(now) {
			return
		}
		rep, err := a.build(pa.alert, now)
		a.setProblem("analysis", err)
		if err != nil {
			a.refundBudget()
			a.p.Logf("warn", "report for %s: %v", pa.alert.Key, err)
			return
		}
		if err := a.reports.Add(rep); err != nil {
			a.setProblem("store", err)
		} else {
			a.setProblem("store", nil)
		}
		a.mu.Lock()
		a.pending = append(a.pending[:idx], a.pending[idx+1:]...)
		if a.notifyOn {
			if len(a.notifyQ) >= maxNotifyQueue {
				a.notifyQ = a.notifyQ[1:]
			}
			a.notifyQ = append(a.notifyQ, rep)
		}
		a.mu.Unlock()
	}
}

func (a *app) build(al pluginsdk.AlertRecord, now time.Time) (Report, error) {
	view, err := a.p.Snapshot()
	if err != nil {
		return Report{}, err
	}
	cs, _ := a.p.Containers()
	names, left := SeriesNames(view, cs, maxSeries)
	rep := Report{Key: al.Key, Severity: al.Severity, Title: al.Title, Fired: al.Time, Created: now.Unix(), Examined: len(names), Skipped: left}
	from, to := al.Time-beforeSec-baselineSec, al.Time+afterSec
	var all []Mover
	for _, n := range names {
		pts, err := a.p.Series(n, from, to, 1)
		if err != nil {
			rep.Failed++
			continue
		}
		if m, ok := Score(n, al.Time, pts); ok {
			all = append(all, m)
		}
	}
	if len(names) > 0 && rep.Failed == len(names) {
		return Report{}, fmt.Errorf("no series could be read")
	}
	rep.Movers = Rank(all, topMovers)
	rep.Events = a.eventsAround(al.Time)
	return rep, nil
}

func (a *app) loop(ctx context.Context) {
	t := time.NewTimer(firstPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.poll()
			t.Reset(pollInterval)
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
	dir := os.Getenv(dataDirEnv)
	if dir == "" && !(len(os.Args) == 2 && os.Args[1] == "manifest") {
		log.Fatalf("%s is not set", dataDirEnv)
	}
	if err := newApp(dir).run(ctx); err != nil {
		log.Fatal(err)
	}
}
