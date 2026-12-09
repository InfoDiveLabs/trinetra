// Command trinetra-plugin-gpu is the Trinetra GPU plugin: utilisation, memory, temperature and power for NVIDIA, AMD and Intel cards.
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
	defaultInterval = 15 * time.Second
	minInterval     = 5 * time.Second
	smiTimeout      = 5 * time.Second
	defaultTempWarn = 85
)

type settings struct {
	interval time.Duration
	tempWarn float64
}

func readSettings(cfg pluginsdk.Config) settings {
	s := settings{interval: cfg.Duration("interval"), tempWarn: float64(cfg.Int("temp_warn"))}
	if s.interval <= 0 {
		s.interval = defaultInterval
	}
	if s.interval < minInterval {
		s.interval = minInterval
	}
	if s.tempWarn <= 0 {
		s.tempWarn = defaultTempWarn
	}
	return s
}

type app struct {
	p     *pluginsdk.Plugin
	src   Sources
	rules *Rules

	pollMu sync.Mutex

	mu         sync.Mutex
	warn       float64
	view       View
	cancel     context.CancelFunc
	done       chan struct{}
	lastStatus string
	warnedRej  bool
}

func newApp(src Sources) *app {
	a := &app{p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), src: src, rules: NewRules(), warn: defaultTempWarn}
	a.p.OnConfig(a.apply)
	a.p.HandleSlot("overview", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return Panel(a.snapshot(), a.currentWarn()), nil
	})
	a.p.HandleSlot("gpus", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return Section(a.snapshot()), nil
	})
	return a
}

func (a *app) snapshot() View {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.view
}

func (a *app) currentWarn() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.warn
}

func (a *app) stop() {
	a.mu.Lock()
	cancel, done := a.cancel, a.done
	a.cancel, a.done = nil, nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (a *app) apply(cfg pluginsdk.Config) {
	a.stop()
	s := readSettings(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.mu.Lock()
	a.warn = s.tempWarn
	a.cancel, a.done = cancel, done
	a.mu.Unlock()
	go func() {
		defer close(done)
		a.pollOnce(ctx)
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.pollOnce(ctx)
			}
		}
	}()
}

func (a *app) pollOnce(ctx context.Context) {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	r := Collect(ctx, a.src, smiTimeout)
	if ctx.Err() != nil {
		return
	}
	v := View{GPUs: r.GPUs, Total: r.Total, Notes: r.Errs}
	if r.Total > len(r.GPUs) {
		v.Notes = append(v.Notes, fmt.Sprintf("%d GPUs found, only the first %d are tracked.", r.Total, len(r.GPUs)))
	}
	for _, g := range r.GPUs {
		if g.Vendor == "intel" {
			v.Notes = append(v.Notes, "Intel GPUs report clock frequency only; utilisation is not available without perf.")
			break
		}
	}
	a.mu.Lock()
	a.view = v
	a.mu.Unlock()

	a.publish(r.GPUs)
	a.send(a.rules.Observe(r.GPUs, a.currentWarn()))
	a.reportStatus(r)
}

func (a *app) publish(gpus []GPU) {
	m := map[string]float64{}
	for _, g := range gpus {
		for k, v := range g.Series() {
			m[k] = v
		}
	}
	if len(m) == 0 {
		return
	}
	resp, err := a.p.Publish(0, m)
	if err != nil {
		a.p.Logf("warn", "publish: %v", err)
		return
	}
	if len(resp.Rejected) > 0 {
		a.mu.Lock()
		first := !a.warnedRej
		a.warnedRej = true
		a.mu.Unlock()
		if first {
			a.p.Logf("warn", "host rejected series %s", strings.Join(resp.Rejected, ", "))
		}
	}
}

func (a *app) reportStatus(r Result) {
	state, msg := "ok", "no GPU found"
	switch n := len(r.GPUs); {
	case n == 1:
		msg = "1 GPU"
	case n > 1:
		msg = fmt.Sprintf("%d GPUs", n)
	}
	if len(r.Errs) > 0 {
		state = "degraded"
		msg = strings.Join(r.Errs, "; ") + "; " + msg
	}
	a.mu.Lock()
	same := a.lastStatus == state+"|"+msg
	a.lastStatus = state + "|" + msg
	a.mu.Unlock()
	if !same {
		_ = a.p.ReportStatus(state, msg)
	}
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
			a.rules.Revert(op)
			a.p.Logf("warn", "alert %s: %v", op.Key, err)
		}
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := newApp(SystemSources())
	defer a.stop()
	if err := a.p.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
