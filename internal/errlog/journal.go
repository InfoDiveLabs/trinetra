package errlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	maxWindowBytes  = 4 << 20
	maxCount        = 1_000_000
	sweepEvery      = 10 * time.Second
	closeWait       = 5 * time.Second
	syncWait        = 2 * time.Second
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
	size  int
	n     int
}

// Journal appends records to a rotating JSONL file from one writer goroutine.
type Journal struct {
	o        Options
	path     string
	mu       sync.RWMutex
	closed   bool
	queue    chan Record
	ctl      chan chan struct{}
	quit     chan struct{}
	done     chan struct{}
	dropped  atomic.Int64
	logged   atomic.Bool
	panicked atomic.Bool
	wmu      sync.Mutex
	dirOK    bool

	windows   map[foldKey]*window
	winBytes  int
	lastSweep time.Time
	drops     int64
	lastDrop  time.Time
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
		ctl:     make(chan chan struct{}),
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

// Write queues r without blocking; a full queue counts it as dropped, and after Close r is written synchronously.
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

// Busy reports whether the write queue is at least half full.
func (j *Journal) Busy() bool {
	return j != nil && len(j.queue) >= cap(j.queue)/2
}

// WriteSync writes r at once, unfolded, and returns the write error; it gives up when the file stays busy for syncWait.
func (j *Journal) WriteSync(r Record) error {
	if j == nil {
		return nil
	}
	if r.Time == "" {
		r.Time = j.o.Now().UTC().Format(time.RFC3339Nano)
	}
	deadline := time.Now().Add(syncWait)
	for !j.wmu.TryLock() {
		if time.Now().After(deadline) {
			return errors.New("journal busy")
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer j.wmu.Unlock()
	return j.writeLine(j.prep(r))
}

// Flush waits up to timeout for queued records and pending fold counts to be written.
func (j *Journal) Flush(timeout time.Duration) {
	if j == nil {
		return
	}
	j.mu.RLock()
	closed := j.closed
	j.mu.RUnlock()
	if closed {
		return
	}
	done := make(chan struct{})
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case j.ctl <- done:
	case <-j.done:
		return
	case <-t.C:
		return
	}
	select {
	case <-done:
	case <-t.C:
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

func (j *Journal) run() {
	defer close(j.done)
	var timer *time.Timer
	var tick <-chan time.Time
	for {
		select {
		case r := <-j.queue:
			j.safely(func() { j.handle(r) })
		case done := <-j.ctl:
			j.drain(true)
			j.closeAll()
			close(done)
		case <-tick:
			timer, tick = nil, nil
			j.safely(func() { j.sweep(j.o.Now()) })
		case <-j.quit:
			if timer != nil {
				timer.Stop()
			}
			j.drain(true)
			j.closeAll()
			return
		}
		j.safely(func() { j.reportDropped(false) })
		open := len(j.windows) > 0 || j.drops > 0
		switch {
		case open && timer == nil:
			timer = time.NewTimer(sweepEvery)
			tick = timer.C
		case !open && timer != nil:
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

func (j *Journal) drain(force bool) {
	for {
		select {
		case r := <-j.queue:
			j.safely(func() { j.handle(r) })
		default:
			j.safely(func() { j.reportDropped(force) })
			return
		}
	}
}

func (j *Journal) reportDropped(force bool) {
	j.drops = addCount64(j.drops, j.dropped.Swap(0))
	if j.drops == 0 {
		return
	}
	now := j.o.Now()
	if !force && !j.lastDrop.IsZero() && now.Sub(j.lastDrop) < FoldWindow {
		return
	}
	n := j.drops
	j.drops, j.lastDrop = 0, now
	j.emitLogged(j.prep(Record{
		Time:      now.UTC().Format(time.RFC3339Nano),
		Level:     LevelWarn,
		Component: "journal",
		Msg:       fmt.Sprintf("journal: %d records dropped", n),
	}), true)
}

func addCount64(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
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
			w.n = addCount(w.n, r.Count)
			j.winBytes -= w.size
			w.last, w.size = r, recSize(r)
			if j.winBytes+w.size > maxWindowBytes {
				w.last.Fields, w.last.Stack = nil, ""
				w.size = recSize(w.last)
			}
			j.winBytes += w.size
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
		j.safely(func() { j.closeWindow(k, w) })
	}
}

func (j *Journal) closeWindow(k foldKey, w *window) {
	delete(j.windows, k)
	j.winBytes -= w.size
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
	r.Count = max(1, min(r.Count, maxCount))
	r = Clean(redact(Clean(r)))
	if r.ErrID == "" {
		r.ErrID = ErrID(r.Component, Template(r.Msg), "")
	}
	return r
}

func redact(r Record) Record {
	r.Msg, r.Stack = RedactSecrets(r.Msg), RedactSecrets(r.Stack)
	if len(r.Fields) > 0 {
		out := make(map[string]string, len(r.Fields))
		for k, v := range r.Fields {
			switch {
			case idKey(k, v):
			case SecretKey(k) && v != "":
				v = redacted
			default:
				v = RedactSecrets(v)
			}
			out[k] = v
		}
		r.Fields = out
	}
	return r
}

func idKey(k, v string) bool {
	return (k == "node_id" || k == "origin_err_id") && v != "" && len(v) <= 64 && strings.Trim(v, "0123456789abcdef") == ""
}

func (j *Journal) emitLogged(r Record, notify bool) {
	err := j.lockedWrite(r)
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

func (j *Journal) lockedWrite(r Record) error {
	j.wmu.Lock()
	defer j.wmu.Unlock()
	return j.writeLine(r)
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
	if !j.dirOK {
		if fi, err := os.Lstat(j.o.Dir); err == nil && fi.IsDir() && fi.Mode().Perm() != 0o700 {
			_ = os.Chmod(j.o.Dir, 0o700)
		}
		j.dirOK = true
	}
	if fi, err := os.Lstat(j.path); err == nil && fi.Size() > 0 && fi.Size()+int64(len(line))+1 > j.o.MaxBytes {
		rotate(j.path, j.o.Keep)
	}
	f, err := os.OpenFile(j.path, os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if fi.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	if fi.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, fi.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(line)
	return err
}

func recSize(r Record) int {
	n := len(r.Time) + len(r.Level) + len(r.Component) + len(r.ErrID) + len(r.Msg) + len(r.Stack) + len(r.Host) + len(r.Version) + 64
	for k, v := range r.Fields {
		n += len(k) + len(v) + 16
	}
	return n
}

func rotate(path string, keep int) {
	_ = os.Remove(path + "." + strconv.Itoa(keep))
	for i := keep - 1; i >= 1; i-- {
		_ = os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
	}
	_ = os.Rename(path, path+".1")
}
