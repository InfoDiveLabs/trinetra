package trinetra

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

const (
	reportMaxCall   = 50
	reportMaxMinute = 600
	reportMaxCount  = 100_000
	groupsCacheFor  = 5 * time.Second
	reportPast      = 10 * time.Minute
	reportFuture    = time.Minute
	reportDropTmpl  = "web: %d forwarded error records dropped over the limit of %d a minute"
)

var errIDRE = regexp.MustCompile(`^[0-9a-f]{12}$`)

type errorsAPI struct {
	dir     string
	journal *errlog.Journal
	now     func() time.Time
	host    string

	mu          sync.Mutex
	cacheAt     time.Time
	cache       []core.ErrorGroup
	windowStart time.Time
	accepted    int
	dropped     int
}

func newErrorsAPI(j *errlog.Journal, host string, now func() time.Time) *errorsAPI {
	return &errorsAPI{dir: j.Dir(), journal: j, now: now, host: host}
}

func daemonErrorsAPI(j *errlog.Journal) core.ErrorsAPI {
	if a := sharedErrorsAPI(j); a != nil {
		return a
	}
	return nil
}

func (a *errorsAPI) Groups(q core.ErrorQuery) ([]core.ErrorGroup, error) {
	if q != (core.ErrorQuery{}) {
		return errlog.Groups(a.dir, q)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.cache != nil && now.Sub(a.cacheAt) < groupsCacheFor && !now.Before(a.cacheAt) {
		return a.cache, nil
	}
	g, err := errlog.Groups(a.dir, q)
	if err != nil {
		return nil, err
	}
	if g == nil {
		g = []core.ErrorGroup{}
	}
	a.cache, a.cacheAt = g, now
	return g, nil
}

func (a *errorsAPI) Get(errID string) (core.ErrorDetail, error) {
	d, ok, err := errlog.Get(a.dir, errID)
	if err != nil {
		return core.ErrorDetail{}, err
	}
	if !ok {
		return core.ErrorDetail{}, fmt.Errorf("%w: error %s", core.ErrNotFound, errID)
	}
	return d, nil
}

func (a *errorsAPI) Crashes() ([]core.CrashInfo, error) {
	return errlog.Crashes(a.dir)
}

func (a *errorsAPI) Crash(name string) (core.CrashReport, error) {
	c, err := errlog.ReadCrash(a.dir, name)
	if errors.Is(err, errlog.ErrCrashName) || errors.Is(err, os.ErrNotExist) {
		return core.CrashReport{}, fmt.Errorf("%w: crash report %s", core.ErrNotFound, name)
	}
	return c, err
}

func (a *errorsAPI) Report(recs []core.ErrorRecord) error {
	if len(recs) > reportMaxCall {
		return fmt.Errorf("errors: at most %d records a call, got %d", reportMaxCall, len(recs))
	}
	now := a.now()
	n := a.admit(now, len(recs))
	for _, r := range recs[:n] {
		a.journal.Write(a.forwarded(r, now))
	}
	return nil
}

func (a *errorsAPI) admit(now time.Time, n int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if now.Sub(a.windowStart) >= time.Minute || now.Before(a.windowStart) {
		if a.dropped > 0 {
			a.journal.Write(errlog.Record{Level: errlog.LevelWarn, Component: "web", Msg: fmt.Sprintf(reportDropTmpl, a.dropped, reportMaxMinute),
				ErrID: errlog.ErrID("web", reportDropTmpl, "")})
		}
		a.windowStart, a.accepted, a.dropped = now, 0, 0
	}
	ok := min(n, reportMaxMinute-a.accepted)
	a.accepted += ok
	a.dropped += n - ok
	return ok
}

func (a *errorsAPI) forwarded(r core.ErrorRecord, now time.Time) core.ErrorRecord {
	r = errlog.Clean(errlog.ForPlugin(errlog.Clean(r)))
	r.Host, r.Version, r.Count = a.host, "", max(1, min(r.Count, reportMaxCount))
	rewritten := r.Component != "web" && !strings.HasPrefix(r.Component, "web:")
	if rewritten {
		r.Component = "web"
	}
	if rewritten || !errIDRE.MatchString(r.ErrID) {
		r.ErrID = errlog.ErrID(r.Component, errlog.Template(r.Msg), "")
	}
	t, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil || t.Before(now.Add(-reportPast)) || t.After(now.Add(reportFuture)) {
		r.Time = now.UTC().Format(time.RFC3339Nano)
	}
	return r
}
