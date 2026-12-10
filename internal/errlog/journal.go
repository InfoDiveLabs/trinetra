package errlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultMaxBytes = 8 << 20
	defaultKeep     = 3
	defaultQueue    = 1024
	maxWindows      = 512
	sweepEvery      = 10 * time.Second
	closeWait       = 5 * time.Second
)

// Options configures a Journal.
type Options struct {
	Dir, Host, Version string
	Now                func() time.Time
	Stderr             io.Writer
	MaxBytes           int64
	Keep, Queue        int
	OnWrite            func(Record)
}

type foldKey struct{ id, host string }

type window struct {
	start time.Time
	last  Record
	n     int
}

type ctlReq struct {
	fold bool
	done chan struct{}
}

// Journal appends records to a rotating JSONL file from one writer goroutine.
type Journal struct {
	o        Options
	path     string
	mu       sync.RWMutex
	closed   bool
	queue    chan Record
	ctl      chan ctlReq
	quit     chan struct{}
	done     chan struct{}
	dropped  atomic.Int64
	logged   atomic.Bool
	panicked atomic.Bool
	wmu      sync.Mutex

	windows   map[foldKey]*window
	lastSweep time.Time
}

// Open starts a journal writing under o.Dir.
func Open(o Options) *Journal {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = defaultMaxBytes
	}
	if o.Keep <= 0 {
		o.Keep = defaultKeep
	}
	if o.Queue <= 0 {
		o.Queue = defaultQueue
	}
	j := &Journal{
		o:       o,
		path:    filepath.Join(o.Dir, FileName),
		queue:   make(chan Record, o.Queue),
		ctl:     make(chan ctlReq),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
		windows: map[foldKey]*window{},
	}
	go j.run()
	return j
}

// Dir returns the journal directory.
func (j *Journal) Dir() string {
	if j == nil {
		return ""
	}
	return j.o.Dir
}

// Write queues r without blocking; a full queue counts it as dropped.
func (j *Journal) Write(r Record) {
	if j == nil {
		return
	}
	if r.Time == "" {
		r.Time = j.o.Now().UTC().Format(time.RFC3339Nano)
	}
	j.mu.RLock()
	if j.closed {
		j.mu.RUnlock()
		j.emitLogged(j.prep(r), false)
		return
	}
	select {
	case j.queue <- r:
	default:
		j.dropped.Add(1)
	}
	j.mu.RUnlock()
}

// WriteSync writes r at once, unfolded, and returns the write error.
func (j *Journal) WriteSync(r Record) error {
	if j == nil {
		return nil
	}
	if r.Time == "" {
		r.Time = j.o.Now().UTC().Format(time.RFC3339Nano)
	}
	j.wmu.Lock()
	defer j.wmu.Unlock()
	return j.writeLine(j.prep(r))
}

// Flush waits up to timeout for queued records and pending fold counts to be written.
func (j *Journal) Flush(timeout time.Duration) {
	if j != nil {
		j.request(true, timeout)
	}
}

// Close writes what is queued and pending fold counts; later writes go straight to the file.
func (j *Journal) Close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return
	}
	j.closed = true
	j.mu.Unlock()
	close(j.quit)
	t := time.NewTimer(closeWait)
	defer t.Stop()
	select {
	case <-j.done:
	case <-t.C:
	}
}

func (j *Journal) wait(timeout time.Duration) bool {
	return j.request(false, timeout)
}

func (j *Journal) request(fold bool, timeout time.Duration) bool {
	j.mu.RLock()
	closed := j.closed
	j.mu.RUnlock()
	if closed {
		return true
	}
	req := ctlReq{fold: fold, done: make(chan struct{})}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case j.ctl <- req:
	case <-j.done:
		return true
	case <-t.C:
		return false
	}
	select {
	case <-req.done:
		return true
	case <-t.C:
		return false
	}
}

func (j *Journal) run() {
	defer close(j.done)
	var timer *time.Timer
	var tick <-chan time.Time
	for {
		select {
		case r := <-j.queue:
			j.safely(func() { j.handle(r) })
		case req := <-j.ctl:
			j.safely(func() {
				j.drain()
				if req.fold {
					j.closeAll()
				}
			})
			close(req.done)
		case <-tick:
			timer, tick = nil, nil
			j.safely(func() { j.sweep(j.o.Now()) })
		case <-j.quit:
			if timer != nil {
				timer.Stop()
			}
			j.safely(j.drain)
			j.safely(j.closeAll)
			return
		}
		j.safely(j.reportDropped)
		switch {
		case len(j.windows) > 0 && timer == nil:
			timer = time.NewTimer(sweepEvery)
			tick = timer.C
		case len(j.windows) == 0 && timer != nil:
			timer.Stop()
			timer, tick = nil, nil
		}
	}
}

func (j *Journal) safely(f func()) {
	defer func() {
		if v := recover(); v != nil && j.panicked.CompareAndSwap(false, true) {
			fmt.Fprintf(j.o.Stderr, "journal: panic: %v\n", v)
		}
	}()
	f()
}

func (j *Journal) drain() {
	for {
		select {
		case r := <-j.queue:
			j.handle(r)
		default:
			j.reportDropped()
			return
		}
	}
}

func (j *Journal) reportDropped() {
	if n := j.dropped.Swap(0); n > 0 {
		j.handle(Record{
			Time:      j.o.Now().UTC().Format(time.RFC3339Nano),
			Level:     LevelWarn,
			Component: "journal",
			Msg:       fmt.Sprintf("journal: %d records dropped", n),
		})
	}
}

func (j *Journal) handle(r Record) {
	now := j.o.Now()
	if now.Sub(j.lastSweep) >= sweepEvery {
		j.sweep(now)
	}
	r = j.prep(r)
	k := foldKey{r.ErrID, r.Host}
	if w, ok := j.windows[k]; ok {
		if now.Sub(w.start) < FoldWindow {
			w.n += r.Count
			w.last = r
			return
		}
		j.closeWindow(k, w)
	}
	j.emitLogged(r, true)
	if len(j.windows) < maxWindows {
		j.windows[k] = &window{start: now}
	}
}

func (j *Journal) sweep(now time.Time) {
	j.lastSweep = now
	for k, w := range j.windows {
		if now.Sub(w.start) >= FoldWindow {
			j.closeWindow(k, w)
		}
	}
}

func (j *Journal) closeAll() {
	for k, w := range j.windows {
		j.closeWindow(k, w)
	}
}

func (j *Journal) closeWindow(k foldKey, w *window) {
	delete(j.windows, k)
	if w.n > 0 {
		r := w.last
		r.Count = w.n
		j.emitLogged(r, true)
	}
}

func (j *Journal) prep(r Record) Record {
	if r.Host == "" {
		r.Host = j.o.Host
	}
	if r.Version == "" {
		r.Version = j.o.Version
	}
	if r.Count < 1 {
		r.Count = 1
	}
	r = Clean(r)
	if r.ErrID == "" {
		r.ErrID = ErrID(r.Component, Template(r.Msg), "")
	}
	return r
}

func (j *Journal) emitLogged(r Record, notify bool) {
	j.wmu.Lock()
	err := j.writeLine(r)
	j.wmu.Unlock()
	if err != nil {
		if j.logged.CompareAndSwap(false, true) {
			fmt.Fprintf(j.o.Stderr, "journal: %s not written: %v\n", j.path, err)
		}
		return
	}
	if notify && j.o.OnWrite != nil {
		j.o.OnWrite(r)
	}
}

func (j *Journal) writeLine(r Record) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(j.o.Dir, 0o700); err != nil {
		return err
	}
	if fi, err := os.Lstat(j.path); err == nil && fi.Size() > 0 && fi.Size()+int64(len(line)) > j.o.MaxBytes {
		rotate(j.path, j.o.Keep)
	}
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	} else if fi.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	_, err = f.Write(line)
	return err
}

func rotate(path string, keep int) {
	_ = os.Remove(path + "." + strconv.Itoa(keep))
	for i := keep - 1; i >= 1; i-- {
		_ = os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
	}
	_ = os.Rename(path, path+".1")
}
