package pluginhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

const maxJobTail = 64 << 10

// ErrUnknownJob is returned for a job id that does not exist, expired, or belongs to another plugin.
var ErrUnknownJob = errors.New("unknown job")

// JobFunc is the work of a job; whatever it writes to out keeps its last bytes.
type JobFunc func(ctx context.Context, out io.Writer) (result any, err error)

// JobOpts tunes a job. A Detached job is not cancelled by StopAll or its timeout, which only marks it timed out.
type JobOpts struct {
	Timeout  time.Duration
	Tail     int
	Detached bool
	Done     func(err error)
}

type tailBuf struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if len(p) > t.max {
		p = p[len(p)-t.max:]
	}
	t.b = append(t.b, p...)
	if len(t.b) >= 2*t.max {
		t.b = append(t.b[:0], t.b[len(t.b)-t.max:]...)
	}
	return n, nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.b[max(0, len(t.b)-t.max):]
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return strings.ToValidUTF8(string(b), "")
}

type job struct {
	st       plugin.JobStatus
	owner    string
	key      string
	running  bool
	timedOut bool
	detached bool
	cancel   context.CancelFunc
	out      *tailBuf
	done     chan struct{}
	endedAt  time.Time
}

// Jobs runs long actions; a goroutine exists only while a job runs.
type Jobs struct {
	now    func() time.Time
	notify func(id, kind string, payload any)
	mu     sync.Mutex
	jobs   map[string]*job
}

// NewJobs returns a runner that tells a job's owner through notify when it ends.
func NewJobs(now func() time.Time, notify func(id, kind string, payload any)) *Jobs {
	if now == nil {
		now = time.Now
	}
	return &Jobs{now: now, notify: notify, jobs: map[string]*job{}}
}

// Start runs fn as a job of pluginID on (kind, target) and returns its id.
func (j *Jobs) Start(pluginID string, kind TargetKind, target string, o JobOpts, fn JobFunc) (string, error) {
	tail := o.Tail
	if tail <= 0 {
		tail = plugin.JobOutputTail
	}
	tail = min(tail, maxJobTail)
	key := string(kind) + "\x00" + target
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	now := j.now()
	ctx, cancel := context.WithCancel(context.Background())
	jb := &job{st: plugin.JobStatus{ID: id, State: plugin.JobRunning, Started: now.Unix()}, owner: pluginID, key: key, running: true,
		detached: o.Detached, cancel: cancel, out: &tailBuf{max: tail}, done: make(chan struct{})}

	j.mu.Lock()
	j.prune(now)
	n := 0
	for _, x := range j.jobs {
		if !x.running {
			continue
		}
		if x.key == key {
			j.mu.Unlock()
			cancel()
			return "", fmt.Errorf("%w: a job is already running on %s", plugin.ErrBusy, target)
		}
		if x.owner == pluginID {
			n++
		}
	}
	if n >= plugin.MaxJobsPerPlugin {
		j.mu.Unlock()
		cancel()
		return "", fmt.Errorf("%w: at most %d jobs at once", plugin.ErrBusy, plugin.MaxJobsPerPlugin)
	}
	j.jobs[id] = jb
	j.mu.Unlock()

	go j.run(ctx, jb, o, fn)
	return id, nil
}

func (j *Jobs) run(ctx context.Context, jb *job, o JobOpts, fn JobFunc) {
	if o.Timeout > 0 {
		t := time.AfterFunc(o.Timeout, func() {
			j.mu.Lock()
			if jb.running {
				jb.timedOut = true
				jb.st.State = plugin.JobTimeout
			}
			j.mu.Unlock()
			if !jb.detached {
				jb.cancel()
			}
		})
		defer t.Stop()
	}
	var res any
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("job panicked: %v", r)
			}
		}()
		res, err = fn(ctx, jb.out)
	}()
	jb.cancel()
	var raw []byte
	var merr error
	if err == nil && res != nil {
		raw, merr = json.Marshal(res)
	}
	var ee *exec.ExitError
	code := 0
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = -1
		fmt.Fprintf(jb.out, "\n%v", err)
	}
	if merr != nil {
		err, code = merr, -1
	}
	now := j.now()
	j.mu.Lock()
	jb.running = false
	jb.endedAt = now
	jb.st.Ended = now.Unix()
	jb.st.ExitCode = code
	jb.st.Result = raw
	if !jb.timedOut {
		jb.st.State = plugin.JobOK
		if err != nil {
			jb.st.State = plugin.JobFailed
		}
	}
	state := jb.st.State
	j.mu.Unlock()
	close(jb.done)
	if o.Done != nil {
		o.Done(err)
	}
	if j.notify != nil {
		j.notify(jb.owner, plugin.EventJobDone, map[string]string{"id": jb.st.ID, "state": state})
	}
}

// Status reports pluginID's job id.
func (j *Jobs) Status(pluginID, id string) (plugin.JobStatus, error) {
	j.mu.Lock()
	j.prune(j.now())
	jb := j.jobs[id]
	if jb == nil || jb.owner != pluginID {
		j.mu.Unlock()
		return plugin.JobStatus{}, ErrUnknownJob
	}
	st := jb.st
	j.mu.Unlock()
	st.Output = jb.out.String()
	return st, nil
}

func (j *Jobs) prune(now time.Time) {
	var fin []string
	for id, jb := range j.jobs {
		switch {
		case jb.running:
		case now.Sub(jb.endedAt) >= plugin.JobKeep:
			delete(j.jobs, id)
		default:
			fin = append(fin, id)
		}
	}
	if len(fin) <= plugin.MaxKeptJobs {
		return
	}
	sort.Slice(fin, func(a, b int) bool { return j.jobs[fin[a]].endedAt.Before(j.jobs[fin[b]].endedAt) })
	for _, id := range fin[:len(fin)-plugin.MaxKeptJobs] {
		delete(j.jobs, id)
	}
}

// StopAll cancels every running job that is not detached and waits briefly for them to return.
func (j *Jobs) StopAll() { j.stop("") }

// Forget stops id's jobs that are not detached and drops its finished ones.
func (j *Jobs) Forget(id string) { j.stop(id) }

func (j *Jobs) stop(owner string) {
	var wait []chan struct{}
	j.mu.Lock()
	for id, jb := range j.jobs {
		if owner != "" && jb.owner != owner {
			continue
		}
		switch {
		case !jb.running:
			if owner != "" {
				delete(j.jobs, id)
			}
		case !jb.detached:
			jb.cancel()
			wait = append(wait, jb.done)
		}
	}
	j.mu.Unlock()
	deadline := time.After(5 * time.Second)
	for _, d := range wait {
		select {
		case <-d:
		case <-deadline:
			return
		}
	}
}
