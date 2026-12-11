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
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxJobTail = 64 << 10

// ErrUnknownJob is returned for a job id that does not exist, expired, or belongs to another plugin.
var ErrUnknownJob = protocol.ErrUnknownJob

var (
	errJobTimeout   = errors.New("job timed out")
	errJobForgotten = errors.New("job's plugin went away")
)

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
	return strings.ToValidUTF8(string(t.b[max(0, len(t.b)-t.max):]), "")
}

type job struct {
	st       protocol.JobStatus
	owner    string
	key      string
	running  bool
	gone     bool
	detached bool
	cancel   context.CancelCauseFunc
	out      *tailBuf
	endedAt  time.Time
}

// Jobs runs long actions; a goroutine exists only while a job runs.
type Jobs struct {
	now    func() time.Time
	notify func(id, kind string, payload any)
	mu     sync.Mutex
	jobs   map[string]*job
	closed bool
	wg     sync.WaitGroup
}

// NewJobs returns a runner that tells a job's owner through notify when it ends.
func NewJobs(now func() time.Time, notify func(id, kind string, payload any)) *Jobs {
	return &Jobs{now: now, notify: notify, jobs: map[string]*job{}}
}

// Start runs fn as a job of pluginID on (kind, target) and returns its id.
func (j *Jobs) Start(pluginID string, kind TargetKind, target string, o JobOpts, fn JobFunc) (string, error) {
	tail := o.Tail
	if tail <= 0 {
		tail = protocol.JobOutputTail
	}
	key := string(kind) + "\x00" + target
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	now := j.now()

	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return "", errors.New("job runner stopped")
	}
	j.prune(now)
	n := 0
	for _, x := range j.jobs {
		if x.running && x.key == key {
			n = protocol.MaxJobsPerPlugin
			break
		}
		if x.running && x.owner == pluginID {
			n++
		}
	}
	if n >= protocol.MaxJobsPerPlugin {
		j.mu.Unlock()
		return "", fmt.Errorf("%w: target busy or job limit reached", protocol.ErrBusy)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	jb := &job{st: protocol.JobStatus{ID: id, State: protocol.JobRunning, Started: now.Unix()}, owner: pluginID, key: key, running: true,
		detached: o.Detached, cancel: cancel, out: &tailBuf{max: min(tail, maxJobTail)}}
	j.jobs[id] = jb
	if !o.Detached {
		j.wg.Add(1)
	}
	j.mu.Unlock()

	safego.Once("plugins:job", func(context.Context) { j.run(ctx, jb, o, fn) })
	return id, nil
}

func (j *Jobs) run(ctx context.Context, jb *job, o JobOpts, fn JobFunc) {
	if !jb.detached {
		defer j.wg.Done()
	}
	var t *time.Timer
	if o.Timeout > 0 {
		t = time.AfterFunc(o.Timeout, func() {
			defer safego.Catch("plugins:job", nil)
			j.mu.Lock()
			if jb.running {
				jb.st.State = protocol.JobTimeout
			}
			j.mu.Unlock()
			if !jb.detached {
				jb.cancel(errJobTimeout)
			}
		})
	}
	var raw []byte
	var err error
	func() {
		defer safego.Catch("plugins", func(v any) { err = fmt.Errorf("job panicked: %v", v) })
		var res any
		if res, err = fn(ctx, jb.out); err == nil && res != nil {
			raw, err = json.Marshal(res)
		}
	}()
	if t != nil {
		t.Stop()
	}
	jb.cancel(nil)
	var ee *exec.ExitError
	code := 0
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = -1
		fmt.Fprintf(jb.out, "\n%v", err)
	}
	now := j.now()
	j.mu.Lock()
	jb.running = false
	jb.endedAt = now
	jb.st.Ended = now.Unix()
	jb.st.ExitCode = code
	jb.st.Result = raw
	switch {
	case jb.st.State == protocol.JobTimeout:
		if err == nil {
			err = errJobTimeout
		}
	case err != nil:
		jb.st.State = protocol.JobFailed
	default:
		jb.st.State = protocol.JobOK
	}
	state, gone := jb.st.State, jb.gone
	j.mu.Unlock()
	if o.Done != nil {
		o.Done(err)
	}
	if !gone {
		j.notify(jb.owner, protocol.EventJobDone, map[string]string{"id": jb.st.ID, "state": state})
	}
}

// Status reports pluginID's job id.
func (j *Jobs) Status(pluginID, id string) (protocol.JobStatus, error) {
	j.mu.Lock()
	j.prune(j.now())
	jb := j.jobs[id]
	if jb == nil || jb.owner != pluginID {
		j.mu.Unlock()
		return protocol.JobStatus{}, ErrUnknownJob
	}
	st := jb.st
	j.mu.Unlock()
	st.Output = jb.out.String()
	return st, nil
}

func (j *Jobs) prune(now time.Time) {
	kept := 0
	for id, jb := range j.jobs {
		switch {
		case jb.running:
		case now.Sub(jb.endedAt) >= protocol.JobKeep:
			delete(j.jobs, id)
		default:
			kept++
		}
	}
	for ; kept > protocol.MaxKeptJobs; kept-- {
		oldest := ""
		for id, jb := range j.jobs {
			if !jb.running && (oldest == "" || jb.endedAt.Before(j.jobs[oldest].endedAt)) {
				oldest = id
			}
		}
		delete(j.jobs, oldest)
	}
}

// StopAll refuses new jobs, cancels every running job that is not detached and waits up to 5s for them to return.
func (j *Jobs) StopAll() {
	j.mu.Lock()
	j.closed = true
	for _, jb := range j.jobs {
		if jb.running && !jb.detached {
			jb.cancel(nil)
		}
	}
	j.mu.Unlock()
	done := make(chan struct{})
	safego.Once("plugins:jobs", func(context.Context) { j.wg.Wait(); close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// Forget cancels id's jobs that are not detached, drops its finished ones and silences the rest.
func (j *Jobs) Forget(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for k, jb := range j.jobs {
		switch {
		case jb.owner != id:
		case !jb.running:
			delete(j.jobs, k)
		default:
			jb.gone = true
			if !jb.detached {
				jb.cancel(errJobForgotten)
			}
		}
	}
}
