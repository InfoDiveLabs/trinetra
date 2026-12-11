package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

const (
	forwardQueue     = 256
	forwardBatch     = 50
	forwardEvery     = 2 * time.Second
	forwardFailEvery = time.Minute
	forwardCloseWait = 3 * time.Second
	droppedTmpl      = "web: %d error records not forwarded: queue full"
)

var webLog = errlog.For("web").Stamped()

// Forwarder sends trinetra-web's error records to the daemon's journal in batches without blocking the caller.
type Forwarder struct {
	report  func([]core.ErrorRecord) error
	log     errlog.Logger
	now     func() time.Time
	every   time.Duration
	queue   chan errlog.Record
	quit    chan struct{}
	done    chan struct{}
	stop    sync.Once
	dropped atomic.Int64

	lost     int
	lastFail time.Time
}

// NewForwarder starts a Forwarder that hands batches to report.
func NewForwarder(report func([]core.ErrorRecord) error) *Forwarder {
	return newForwarder(report, errlog.For("web").Stamped(), time.Now, forwardEvery)
}

func newForwarder(report func([]core.ErrorRecord) error, log errlog.Logger, now func() time.Time, every time.Duration) *Forwarder {
	f := &Forwarder{
		report: report, log: log, now: now, every: every,
		queue: make(chan errlog.Record, forwardQueue),
		quit:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	safego.Go("web:forward", f.run)
	return f
}

// Write queues r for the daemon; a full queue drops and counts it.
func (f *Forwarder) Write(r errlog.Record) {
	select {
	case f.queue <- r:
	default:
		f.dropped.Add(1)
	}
}

// Close sends what is queued and stops the Forwarder.
func (f *Forwarder) Close() {
	f.stop.Do(func() { close(f.quit) })
	t := time.NewTimer(forwardCloseWait)
	defer t.Stop()
	select {
	case <-f.done:
	case <-t.C:
	}
}

func (f *Forwarder) run(context.Context) {
	t := time.NewTicker(f.every)
	defer t.Stop()
	var batch []core.ErrorRecord
	seen := map[string]int{}
	flush := func() {
		f.send(batch)
		batch = nil
		clear(seen)
	}
	add := func(r errlog.Record) {
		r = errlog.Clean(r)
		r.Count = max(1, r.Count)
		if i, ok := seen[r.ErrID]; ok && r.ErrID != "" {
			batch[i].Count = min(batch[i].Count, math.MaxInt-r.Count) + r.Count
			return
		}
		seen[r.ErrID] = len(batch)
		batch = append(batch, r)
		if len(batch) >= forwardBatch {
			flush()
		}
	}
	for {
		select {
		case r := <-f.queue:
			add(r)
		case <-t.C:
			flush()
		case <-f.quit:
			for drained := false; !drained; {
				select {
				case r := <-f.queue:
					add(r)
				default:
					drained = true
				}
			}
			flush()
			close(f.done)
			return
		}
	}
}

func (f *Forwarder) send(batch []core.ErrorRecord) {
	n := f.dropped.Swap(0)
	switch {
	case n > 0 && len(batch) < forwardBatch:
		batch = append(batch, errlog.Record{
			Time:      f.now().UTC().Format(time.RFC3339Nano),
			Level:     errlog.LevelWarn,
			Component: "web",
			ErrID:     errlog.ErrID("web", droppedTmpl, ""),
			Msg:       fmt.Sprintf(droppedTmpl, n),
			Fields:    map[string]string{"dropped": strconv.FormatInt(n, 10)},
		})
	case n > 0:
		f.dropped.Add(n)
		n = 0
	}
	if len(batch) == 0 {
		return
	}
	err := f.report(batch)
	if err == nil {
		return
	}
	f.lost += len(batch)
	if n > 0 {
		f.lost += int(n) - 1
	}
	now := f.now()
	if !f.lastFail.IsZero() && now.Sub(f.lastFail) < forwardFailEvery {
		return
	}
	f.lastFail = now
	f.log.Infof("web: forwarding error records to the daemon failed: %v; %d records dropped", err, f.lost)
	f.lost = 0
}

type forwardHandler struct {
	slog.Handler
	fwd    *Forwarder
	attrs  []slog.Attr
	prefix string
}

// NewForwardHandler returns errlog's stderr handler that also sends WARN and above to fwd.
func NewForwardHandler(stderr io.Writer, fwd *Forwarder) slog.Handler {
	return forwardHandler{Handler: errlog.NewHandler(stderr, nil), fwd: fwd}
}

func (h forwardHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if r.Level < slog.LevelWarn {
		return err
	}
	if h.prefix != "" {
		p := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
		r.Attrs(func(a slog.Attr) bool {
			a.Key = h.prefix + a.Key
			p.AddAttrs(a)
			return true
		})
		r = p
	}
	if rec, ok := errlog.RecordFrom(r, h.attrs); ok {
		h.fwd.Write(rec)
	}
	return err
}

func (h forwardHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := h
	c.Handler = h.Handler.WithAttrs(attrs)
	c.attrs = h.attrs[:len(h.attrs):len(h.attrs)]
	for _, a := range attrs {
		c.attrs = append(c.attrs, slog.Attr{Key: h.prefix + a.Key, Value: a.Value})
	}
	return c
}

func (h forwardHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := h
	c.Handler = h.Handler.WithGroup(name)
	c.prefix = h.prefix + name + "."
	return c
}
