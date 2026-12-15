package trinetra

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// integChild is a child whose update apply is faked: it records the update in state.json
// the way the guard would and switches the version it reports.
type integChild struct {
	t       *testing.T
	name    string
	paths   updatePaths
	cfg     *config.Config
	old     bool
	agent   *rolloutAgent
	rep     *updateReporter
	outcome string

	mu      sync.Mutex
	running string
	gate    chan struct{}
	applied []time.Time
	entered chan struct{}
}

func newIntegChild(t *testing.T, name string, old bool) *integChild {
	t.Helper()
	root := t.TempDir()
	c := &integChild{t: t, name: name, old: old, cfg: config.Default(), running: "0.5.0", outcome: "committed",
		paths:   updatePaths{BinDir: filepath.Join(root, "bin"), StateDir: filepath.Join(root, "state")},
		entered: make(chan struct{}, 4)}
	c.rep = &updateReporter{cfg: func() *config.Config { return c.cfg }, paths: c.paths, running: c.runningVersion}
	c.agent = newRolloutAgent(rolloutAgentDeps{
		path: filepath.Join(root, "fleet-child", "rollout.json"), cfg: func() *config.Config { return c.cfg }, slot: &updateSlot{},
		paths: c.paths, running: c.runningVersion, src: func() update.Source { return update.DirSource{Dir: "unused"} }, log: funcLog(t.Logf),
		apply: c.apply,
	})
	c.rep.offer = c.agent.Report
	return c
}

func (c *integChild) runningVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func (c *integChild) appliedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.applied)
}

func (c *integChild) apply(ctx context.Context, _ updater, _ *config.Config, opts applyOptions) error {
	c.mu.Lock()
	c.applied = append(c.applied, time.Now())
	gate := c.gate
	c.mu.Unlock()
	c.entered <- struct{}{}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := update.Result{Version: opts.Version, From: c.running, Outcome: c.outcome, At: time.Now().Unix(), Origin: opts.Origin}
	if c.outcome == "committed" {
		c.running = opts.Version
	} else {
		res.Detail = "health gate failed"
	}
	st, _ := update.LoadState(c.paths.dir())
	st.Last = &res
	return update.SaveState(c.paths.dir(), st)
}

func (c *integChild) live() (fleet.LiveUpdate, error) {
	lu := fleet.LiveUpdate{Version: "v" + c.runningVersion()}
	if !c.old {
		lu.Update = c.rep.Report()
	}
	return lu, nil
}

type integFleet struct {
	t       *testing.T
	m       *e2eMaster
	hub     *fleet.Hub
	tracker *fleet.Tracker
	path    string
	eng     atomic.Pointer[rolloutEngine]
	kids    map[string]*integChild

	mu     sync.Mutex
	audits []string
	down   map[string]bool

	stopTick func()
}

func newIntegFleet(t *testing.T, settings func(*rolloutState)) *integFleet {
	t.Helper()
	f := &integFleet{t: t, kids: map[string]*integChild{}, down: map[string]bool{}, hub: fleet.NewHub(funcLog(t.Logf)), tracker: fleet.NewTracker(fleet.DefaultTrackerConfig(time.Minute))}
	f.m = newE2EMasterWith(t, nil)
	f.m.hub = f.hub
	f.m.onContact = func(id string, now time.Time, u *fleet.LiveUpdate) {
		f.tracker.Seen(id, now.Unix(), 0)
		if e := f.eng.Load(); e != nil {
			e.Observe(id, now, u)
		}
	}
	f.m.srv.Close()
	f.m.start(t, "")
	t.Cleanup(func() { f.m.srv.Close() })
	f.hub.OnConnect(func(id string) {
		if e := f.eng.Load(); e != nil {
			e.OnConnect(id)
		}
	})
	f.path = filepath.Join(t.TempDir(), "rollout.json")
	store := openRolloutStore(f.path)
	if err := store.Mutate(func(st *rolloutState) error {
		st.Settings.IncludeMaster = false
		st.Settings.BatchSize = "1"
		st.Settings.Soak = rollout.Duration(300 * time.Millisecond)
		st.Settings.CanarySoak = rollout.Duration(300 * time.Millisecond)
		st.Settings.NodeTimeout = rollout.Duration(30 * time.Second)
		if settings != nil {
			settings(st)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.eng.Store(f.newEngine())
	return f
}

func (f *integFleet) newEngine() *rolloutEngine {
	store := openRolloutStore(f.path)
	return newRolloutEngine(rolloutDeps{
		store: store,
		cache: func() (rolloutCache, error) { return &fakeRolloutCache{cached: true}, nil },
		nodes: f.m.reg.List,
		link: func(id string) string {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.down[id] {
				return string(fleet.StateDown)
			}
			return string(f.tracker.State(id))
		},
		push: f.hub.Push,
		audit: func(actor, action, target, detail string, _ int64) {
			f.mu.Lock()
			f.audits = append(f.audits, action+"|"+target+"|"+detail)
			f.mu.Unlock()
		},
		selfReport:      func() *fleet.UpdateReport { return selfReportFor("0.5.0") },
		selfName:        func() string { return "master" },
		applySelf:       func(string, string) error { return nil },
		source:          func() update.Source { return update.DirSource{Dir: "unused"} },
		keys:            testKeys(),
		checkEvery:      func() time.Duration { return 24 * time.Hour },
		now:             time.Now,
		log:             funcLog(f.t.Logf),
		start:           time.Now(),
		submit:          func(Alert) {},
		recoverIncident: func(string, string, time.Time) {},
	})
}

func (f *integFleet) addChild(name string, old bool, tags ...string) *integChild {
	f.t.Helper()
	c := newIntegChild(f.t, name, old)
	ob, err := fleet.OpenOutbox(f.t.TempDir(), 1<<20)
	if err != nil {
		f.t.Fatal(err)
	}
	ec := newE2EChildOpts(f.t, f.m, ob, e2eChildOpts{Name: name, Tags: tags, Live: c.live, LiveEvery: 50 * time.Millisecond,
		OnFrame: func(fr fleet.Frame) {
			if !c.old {
				c.agent.HandleFrame(fr)
			}
		}})
	ec.runShipper(f.t)
	f.kids[name] = c
	return c
}

func (f *integFleet) startTicking() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(40 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tk.C:
				f.eng.Load().Tick(now)
			}
		}
	}()
	f.stopTick = func() { cancel(); <-done }
	f.t.Cleanup(func() { f.stopTick() })
}

func (f *integFleet) restartEngine() {
	f.stopTick()
	f.eng.Store(f.newEngine())
	f.startTicking()
}

func (f *integFleet) active() *rollout.Rollout { return f.eng.Load().d.store.Snapshot().Active }

func (f *integFleet) auditCount(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.audits {
		if strings.Contains(a, substr) {
			n++
		}
	}
	return n
}

func waitRollout(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (f *integFleet) waitRegistered(n int) {
	f.t.Helper()
	waitRollout(f.t, "children to join and come online", func() bool {
		nodes := f.m.reg.List()
		if len(nodes) < n {
			return false
		}
		for _, nd := range nodes {
			if f.tracker.State(nd.ID) != fleet.StateOnline {
				return false
			}
		}
		return true
	})
}

func (f *integFleet) idOf(name string) string {
	for _, n := range f.m.reg.List() {
		if n.Name == name {
			return n.ID
		}
	}
	return ""
}

func TestRolloutIntegrationFullRolloutAndOldChild(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c3 := f.addChild("c3", true)
	f.waitRegistered(3)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	waitRollout(t, "rollout to complete", func() bool { return f.auditCount(rollout.EventComplete) > 0 })

	if c1.runningVersion() != "0.5.1" || c2.runningVersion() != "0.5.1" {
		t.Fatalf("running: c1=%s c2=%s", c1.runningVersion(), c2.runningVersion())
	}
	if c1.appliedCount() != 1 || c2.appliedCount() != 1 || c3.appliedCount() != 0 {
		t.Fatalf("applies: c1=%d c2=%d c3=%d", c1.appliedCount(), c2.appliedCount(), c3.appliedCount())
	}
	if !c1.applied[0].Before(c2.applied[0]) {
		t.Fatalf("canary %v did not go before the batch %v", c1.applied[0], c2.applied[0])
	}
	a := f.active()
	if a == nil || a.Phase != rollout.PhaseCatchup || a.Paused {
		t.Fatalf("active = %+v", a)
	}
	if rec := a.Nodes[f.idOf("c3")]; rec == nil || rec.State != rollout.NodeSkipped || rec.Skip != rollout.SkipUnsupported {
		t.Fatalf("old child record = %+v", rec)
	}
	if f.auditCount(rollout.EventHealthy) < 2 {
		t.Fatalf("audits = %v", f.audits)
	}
}

func TestRolloutIntegrationCanaryRollbackPausesAndSparesTheRest(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c1.outcome = "rolled_back"
	f.waitRegistered(2)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	waitRollout(t, "rollout to pause", func() bool {
		a := f.active()
		return a != nil && a.Paused && a.PauseReason == rollout.PauseFailure
	})
	time.Sleep(500 * time.Millisecond)
	if c2.appliedCount() != 0 || c2.agent.Report() != nil {
		t.Fatalf("the second child was offered the release: applied=%d report=%+v", c2.appliedCount(), c2.agent.Report())
	}
	if c1.runningVersion() != "0.5.0" {
		t.Fatalf("canary runs %s after its rollback", c1.runningVersion())
	}
	if rec := f.active().Nodes[f.idOf("c1")]; rec == nil || rec.State != rollout.NodeFailed {
		t.Fatalf("canary record = %+v", rec)
	}
}

func TestRolloutIntegrationEngineRestartMidBatchCompletes(t *testing.T) {
	f := newIntegFleet(t, nil)
	f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c3 := f.addChild("c3", false)
	c2.gate = make(chan struct{})
	f.waitRegistered(3)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c2.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first batch never reached c2")
	}
	f.restartEngine()
	close(c2.gate)
	waitRollout(t, "rollout to complete after the restart", func() bool { return f.auditCount(rollout.EventComplete) > 0 })
	for _, c := range []*integChild{c2, c3} {
		if c.runningVersion() != "0.5.1" || c.appliedCount() != 1 {
			t.Fatalf("%s: running=%s applies=%d", c.name, c.runningVersion(), c.appliedCount())
		}
	}
	if a := f.active(); a == nil || a.Phase != rollout.PhaseCatchup {
		t.Fatalf("active = %+v", a)
	}
}

func (f *integFleet) pausedForCanaryFailure() {
	f.t.Helper()
	waitRollout(f.t, "rollout to pause", func() bool {
		a := f.active()
		return a != nil && a.Paused && a.PauseReason == rollout.PauseFailure
	})
}

func TestRolloutIntegrationRetriedCanaryPassesThenResumeContinues(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c1.outcome = "rolled_back"
	f.waitRegistered(2)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	f.pausedForCanaryFailure()
	if err := f.eng.Load().Resume("op"); err == nil || !strings.Contains(err.Error(), "canary c1 failed") {
		t.Fatalf("resume must be refused while the canary is failed: %v", err)
	}
	c1.mu.Lock()
	c1.outcome = "committed"
	c1.mu.Unlock()
	if err := f.eng.Load().Retry(f.idOf("c1"), "op"); err != nil {
		t.Fatal(err)
	}
	waitRollout(t, "the canary to pass its retry", func() bool {
		a := f.active()
		return a != nil && a.Nodes[f.idOf("c1")].State == rollout.NodeHealthy
	})
	if c1.runningVersion() != "0.5.1" || c1.appliedCount() != 2 || c2.appliedCount() != 0 || !f.active().Paused {
		t.Fatalf("c1 %s/%d c2 applies %d paused %v", c1.runningVersion(), c1.appliedCount(), c2.appliedCount(), f.active().Paused)
	}
	if err := f.eng.Load().Resume("op"); err != nil {
		t.Fatalf("resume after the canary passed: %v", err)
	}
	waitRollout(t, "rollout to complete", func() bool { return f.auditCount(rollout.EventComplete) > 0 })
	if c2.runningVersion() != "0.5.1" || c2.appliedCount() != 1 {
		t.Fatalf("c2 %s/%d", c2.runningVersion(), c2.appliedCount())
	}
}

func TestRolloutIntegrationEngineRestartMidCanaryRetryKeepsItAlone(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c1.outcome = "rolled_back"
	f.waitRegistered(2)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	f.pausedForCanaryFailure()
	c1.mu.Lock()
	c1.outcome = "committed"
	c1.gate = make(chan struct{})
	c1.mu.Unlock()
	if err := f.eng.Load().Retry(f.idOf("c1"), "op"); err != nil {
		t.Fatal(err)
	}
	waitRollout(t, "the retried canary to start applying", func() bool { return c1.appliedCount() == 2 })
	f.restartEngine()
	if a := f.active(); a == nil || !a.Paused || !a.Nodes[f.idOf("c1")].Retried {
		t.Fatalf("the retry did not survive the restart: %+v", a)
	}
	close(c1.gate)
	waitRollout(t, "the canary to pass after the restart", func() bool {
		return f.active().Nodes[f.idOf("c1")].State == rollout.NodeHealthy
	})
	time.Sleep(300 * time.Millisecond)
	if c2.appliedCount() != 0 || !f.active().Paused {
		t.Fatalf("c2 applies %d paused %v", c2.appliedCount(), f.active().Paused)
	}
	if err := f.eng.Load().Resume("op"); err != nil {
		t.Fatal(err)
	}
}

func (f *integFleet) setDown(name string, down bool) {
	f.mu.Lock()
	f.down[f.idOf(name)] = down
	f.mu.Unlock()
}

func TestRolloutIntegrationOfflineCanaryBlocksBatchesUntilItIsBack(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	f.waitRegistered(2)
	f.setDown("c1", true)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	waitRollout(t, "the canary to be deferred", func() bool {
		a := f.active()
		return a != nil && a.Nodes[f.idOf("c1")] != nil && a.Nodes[f.idOf("c1")].State == rollout.NodeDeferred
	})
	time.Sleep(time.Second)
	if c2.appliedCount() != 0 || c1.appliedCount() != 0 || f.active().Phase != rollout.PhaseCanary {
		t.Fatalf("batches must wait for the canary: c1 %d c2 %d phase %s", c1.appliedCount(), c2.appliedCount(), f.active().Phase)
	}
	f.setDown("c1", false)
	waitRollout(t, "rollout to complete", func() bool { return f.auditCount(rollout.EventComplete) > 0 })
	if c1.runningVersion() != "0.5.1" || c2.runningVersion() != "0.5.1" {
		t.Fatalf("c1 %s c2 %s", c1.runningVersion(), c2.runningVersion())
	}
}

func TestRolloutIntegrationOfferedCanaryGoingUnreachableIsJudgedByItsResult(t *testing.T) {
	f := newIntegFleet(t, nil)
	c1 := f.addChild("c1", false, "canary")
	c2 := f.addChild("c2", false)
	c1.outcome = "rolled_back"
	c1.gate = make(chan struct{})
	f.waitRegistered(2)
	f.startTicking()
	if _, err := f.eng.Load().Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c1.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the canary was never offered")
	}
	f.setDown("c1", true)
	time.Sleep(time.Second)
	if st := f.active().Nodes[f.idOf("c1")].State; st == rollout.NodeDeferred || st == rollout.NodeFailed || c2.appliedCount() != 0 {
		t.Fatalf("c1 %s c2 applies %d", st, c2.appliedCount())
	}
	f.setDown("c1", false)
	close(c1.gate)
	f.pausedForCanaryFailure()
	time.Sleep(300 * time.Millisecond)
	if f.active().Nodes[f.idOf("c1")].State != rollout.NodeFailed || c2.appliedCount() != 0 {
		t.Fatalf("c1 %+v c2 applies %d", f.active().Nodes[f.idOf("c1")], c2.appliedCount())
	}
}
