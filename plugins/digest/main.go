// Command trinetra-plugin-digest is the Trinetra digest plugin: a daily or weekly plain-text report sent through the notification channels.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	dataDirEnv   = "TRINETRA_PLUGIN_DATA_DIR"
	tickEvery    = 30 * time.Second
	retryAfter   = 10 * time.Minute
	historyLimit = 1000
	resAuto      = 2
	maxDisks     = 8
	dataSeries   = "cpu"
	clampSlack   = 15 * time.Minute
)

type state struct {
	LastSent     int64  `json:"last_sent"`
	LastReport   string `json:"last_report,omitempty"`
	LastReportAt int64  `json:"last_report_at,omitempty"`
}

type app struct {
	p      *pluginsdk.Plugin
	dir    string
	now    func() time.Time
	notify func(title, body, severity string) error

	sendMu sync.Mutex
	mu     sync.Mutex
	sched  Schedule
	cfgErr string
	st     state
	loaded bool
	manual bool
	err    string
	tried  time.Time

	kick chan struct{}
	done chan struct{}
	once sync.Once
	stop sync.Once
}

func newApp(dir string) *app {
	a := &app{dir: dir, now: time.Now, kick: make(chan struct{}, 1), done: make(chan struct{})}
	a.p = pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
	a.notify = a.p.Notify
	a.sched = Schedule{Weekly: true, Hour: 9, Weekday: time.Monday, Loc: time.Local}
	a.p.HandleValidateConfig(validateConfig)
	a.p.OnConfig(a.apply)
	a.p.HandleSlot("report", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return a.page(), nil
	})
	a.p.HandleAction("send-now", func(ctx context.Context, req pluginsdk.ActionRequest) (pluginsdk.ActionResult, error) {
		if err := a.sendReport(false); err != nil {
			return pluginsdk.ActionResult{OK: false, Message: err.Error()}, nil
		}
		return pluginsdk.ActionResult{OK: true, Message: "Report sent"}, nil
	})
	return a
}

func parseSchedule(cfg pluginsdk.Config) (Schedule, pluginsdk.FieldErrors) {
	errs := pluginsdk.FieldErrors{}
	s := Schedule{Weekly: cfg.String("schedule") != "daily"}
	at := cfg.String("at")
	if at == "" {
		at = "09:00"
	}
	var err error
	if s.Hour, s.Minute, err = ParseClock(at); err != nil {
		errs["at"] = err.Error()
	}
	wd := cfg.String("weekday")
	if wd == "" {
		wd = "Mon"
	}
	if s.Weekday, err = ParseWeekday(wd); err != nil {
		errs["weekday"] = err.Error()
	}
	if s.Loc, err = ParseZone(cfg.String("timezone")); err != nil {
		errs["timezone"] = err.Error()
	}
	if len(errs) == 0 {
		errs = nil
	}
	return s, errs
}

func validateConfig(cfg pluginsdk.Config) pluginsdk.FieldErrors {
	_, errs := parseSchedule(cfg)
	return errs
}

func (a *app) statePath() string { return filepath.Join(a.dir, "state.json") }

func (a *app) load() {
	a.loaded = true
	if a.dir == "" {
		return
	}
	raw, err := os.ReadFile(a.statePath())
	if err != nil {
		return
	}
	if json.Unmarshal(raw, &a.st) != nil {
		a.st = state{}
	}
}

func (a *app) save() {
	if a.dir == "" {
		return
	}
	raw, _ := json.Marshal(a.st)
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		a.p.Logf("warn", "state dir: %v", err)
		return
	}
	tmp := a.statePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		a.p.Logf("warn", "state: %v", err)
		return
	}
	if err := os.Rename(tmp, a.statePath()); err != nil {
		a.p.Logf("warn", "state: %v", err)
	}
}

func (a *app) apply(cfg pluginsdk.Config) {
	s, errs := parseSchedule(cfg)
	a.mu.Lock()
	if !a.loaded {
		a.load()
		if a.st.LastSent == 0 {
			a.st.LastSent = a.now().Unix()
			a.save()
		}
	}
	if errs != nil {
		a.cfgErr = fmt.Sprint(errs)
	} else {
		a.sched, a.cfgErr = s, ""
	}
	a.mu.Unlock()
	if !a.manual {
		a.once.Do(func() { go a.loop() })
	}
	select {
	case a.kick <- struct{}{}:
	default:
	}
	a.status()
}

func (a *app) status() {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, msg := "ok", "next report "+a.sched.Next(a.now()).In(a.sched.Loc).Format("2 Jan 15:04 MST")
	switch {
	case a.cfgErr != "":
		st, msg = "degraded", "settings problem: "+a.cfgErr
	case a.err != "":
		st, msg = "degraded", "last send failed: "+a.err
	}
	_ = a.p.ReportStatus(st, msg)
}

func (a *app) loop() {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		a.tick()
		select {
		case <-a.done:
			return
		case <-t.C:
		case <-a.kick:
		}
	}
}

// tick sends the scheduled report when one is owed and not tried within the last retryAfter.
func (a *app) tick() {
	now := a.now()
	a.mu.Lock()
	if !a.loaded {
		a.mu.Unlock()
		return
	}
	prev, due := a.sched.Due(now, time.Unix(a.st.LastSent, 0))
	retry := a.tried.IsZero() || !a.tried.After(prev) || now.Sub(a.tried) >= retryAfter
	a.mu.Unlock()
	if !due || !retry {
		return
	}
	if err := a.sendReport(true); err != nil {
		a.p.Logf("warn", "scheduled report: %v", err)
	}
}

func (a *app) generate(now time.Time, sc Schedule) (string, error) {
	start := now.Add(-sc.Period())
	hist, err := a.p.AlertHistory(start.Unix(), now.Unix(), historyLimit)
	if err != nil {
		return "", fmt.Errorf("alert history: %w", err)
	}
	in := Input{Start: start, End: now, Loc: sc.Loc, Hist: hist, HistCapped: len(hist) >= historyLimit, Label: "daily"}
	if sc.Weekly {
		in.Label = "weekly"
	}
	if nodes, err := a.p.FleetNodes(); err == nil {
		in.Nodes = nodes
	} else {
		a.p.Logf("warn", "fleet nodes: %v", err)
	}
	in.Disks = a.diskChanges(start, now)
	in.DataFrom = a.dataFrom(start, now)
	return Build(in), nil
}

// dataFrom returns when the core cpu series starts, or the zero time when it has no data in the period or cannot be read.
func (a *app) dataFrom(start, end time.Time) time.Time {
	pts, err := a.p.Series(dataSeries, start.Unix(), end.Unix(), resAuto)
	if err != nil || len(pts) == 0 {
		return time.Time{}
	}
	first := time.Unix(pts[0].TS, 0)
	if first.Sub(start) <= clampSlack {
		return time.Time{}
	}
	return first
}

func (a *app) diskChanges(start, end time.Time) []DiskChange {
	view, err := a.p.Snapshot()
	if err != nil {
		a.p.Logf("warn", "snapshot: %v", err)
		return nil
	}
	var out []DiskChange
	for _, d := range view.Disks {
		if len(out) == maxDisks {
			break
		}
		pts, err := a.p.Series("disk:"+d.Mount, start.Unix(), end.Unix(), resAuto)
		if err != nil || len(pts) < 2 {
			continue
		}
		out = append(out, DiskChange{Mount: d.Mount, From: pts[0].Avg, To: pts[len(pts)-1].Avg})
	}
	return out
}

// sendReport builds and sends the report. Only a scheduled send moves the last-sent mark.
func (a *app) sendReport(scheduled bool) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	now := a.now()
	a.mu.Lock()
	sc := a.sched
	a.mu.Unlock()

	body, err := a.generate(now, sc)
	if err == nil {
		title := fmt.Sprintf("Trinetra report, %s", now.In(sc.Loc).Format("2 Jan 2006"))
		err = a.notify(title, body, "info")
	}
	a.mu.Lock()
	if scheduled {
		a.tried = now
	}
	if err != nil {
		a.err = err.Error()
		a.mu.Unlock()
		a.status()
		return err
	}
	a.err = ""
	a.st.LastReport, a.st.LastReportAt = body, now.Unix()
	if scheduled {
		a.st.LastSent = now.Unix()
	}
	a.save()
	a.mu.Unlock()
	a.status()
	return nil
}

func (a *app) shutdown() { a.stop.Do(func() { close(a.done) }) }

func (a *app) run(ctx context.Context) error {
	defer a.shutdown()
	if a.dir != "" {
		if err := os.MkdirAll(a.dir, 0o700); err != nil {
			return errors.New("data dir: " + err.Error())
		}
	}
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp(os.Getenv(dataDirEnv)).run(ctx); err != nil {
		log.Fatal(err)
	}
}
