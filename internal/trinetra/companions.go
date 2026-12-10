package trinetra

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

// companionSpec describes one supervised companion process.
type companionSpec struct {
	Name    string
	Resolve func() (string, error)
	Env     []string
	Start   func(path string, env []string) (supervisedProc, error)
	OnExit  func(exitErr error, uptime time.Duration) (retry bool)
	// OnStartFail, when set, sees every resolve or spawn failure; returning false stops supervision.
	OnStartFail func(err error) (retry bool)
	Log         errlog.Logger
	// QuietExit logs the exit line at info because OnExit journals the exit itself.
	QuietExit bool
}

// firstPartyCompanionNames returns the bundled companions ("ctl", "web").
func firstPartyCompanionNames() []string { return []string{"ctl", "web"} }

// superviseCompanion resolves and spawns the companion before every attempt, restarts it with
// capped backoff until stopCh closes or OnExit returns false, and resets backoff after webBackoffReset.
func superviseCompanion(spec companionSpec, stopCh <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	// Pdeathsig fires when the spawning thread exits; pinning this goroutine to its thread
	// keeps the runtime from retiring that thread while the child runs.
	runtime.LockOSThread()
	log := spec.Log
	bin := "trinetra-" + spec.Name

	backoff := webBackoffMin
	for {
		select {
		case <-stopCh:
			return
		default:
		}

		path, err := spec.Resolve()
		if err != nil {
			log.Warnf("%s: refusing to start %s: %v (run `trinetra install` after a rebuild)", spec.Name, bin, err)
			if spec.OnStartFail != nil && !spec.OnStartFail(err) {
				return
			}
			if !sleepOrStop(backoff, stopCh) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		proc, err := spec.Start(path, spec.Env)
		if err != nil {
			log.Warnf("%s: failed to spawn %s: %v", spec.Name, path, err)
			if spec.OnStartFail != nil && !spec.OnStartFail(err) {
				return
			}
			if !sleepOrStop(backoff, stopCh) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		start := timeNow()
		waitCh := make(chan error, 1)
		safego.Once("companion:"+spec.Name+":wait", func(context.Context) { waitCh <- proc.Wait() })
		select {
		case <-stopCh:
			_ = proc.Kill()
			<-waitCh
			return
		case werr := <-waitCh:
			if spec.QuietExit {
				log.Infof("%s: %s exited: %v", spec.Name, bin, werr)
			} else {
				log.Warnf("%s: %s exited: %v", spec.Name, bin, werr)
			}
			uptime := timeNow().Sub(start)
			if spec.OnExit != nil && !spec.OnExit(werr, uptime) {
				return
			}
			if uptime >= webBackoffReset {
				backoff = webBackoffMin
			}
			if !sleepOrStop(backoff, stopCh) {
				return
			}
			backoff = nextBackoff(backoff)
		}
	}
}

// startCompanion supervises spec under safego with restarts and returns a stop func that blocks until supervision has ended; safe to call more than once.
func startCompanion(spec companionSpec) (stop func()) {
	stopCh := make(chan struct{})
	done := make(chan struct{})
	var running atomic.Bool
	safego.Go("companion:"+spec.Name, func(context.Context) {
		running.Store(true)
		defer running.Store(false)
		superviseCompanion(spec, stopCh, make(chan struct{}))
		close(done)
	})
	var once sync.Once
	return func() {
		once.Do(func() { close(stopCh) })
		for {
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
				if !running.Load() {
					return
				}
			}
		}
	}
}
