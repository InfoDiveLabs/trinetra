package trinetra

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

type fakeRolloutCache struct {
	mu       sync.Mutex
	cached   bool
	ensured  []string
	arches   [][]string
	manifest update.Manifest
	ensureFn func() error
}

func (c *fakeRolloutCache) EnsureCached(_ context.Context, _ update.Source, version string, arches []string) (update.Manifest, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensured = append(c.ensured, version)
	c.arches = append(c.arches, arches)
	if c.ensureFn != nil {
		if err := c.ensureFn(); err != nil {
			return update.Manifest{}, err
		}
	}
	c.cached = true
	return c.manifest, nil
}

func (c *fakeRolloutCache) Has(string, []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cached
}

func (c *fakeRolloutCache) Manifest(string) (update.Manifest, error) { return c.manifest, nil }

func (c *fakeRolloutCache) Prune(int, string) error { return nil }

func (c *fakeRolloutCache) StorePointer(string, []byte, []byte) (update.Pointer, error) {
	return update.Pointer{}, nil
}

type rolloutPush struct {
	node  string
	frame fleet.Frame
}

type rolloutHarness struct {
	t       *testing.T
	dir     string
	now     time.Time
	store   *rolloutStore
	cache   *fakeRolloutCache
	nodes   []fleet.Node
	states  map[string]string
	pushed  []rolloutPush
	applied []string
	audits  []string
	self    *fleet.UpdateReport
	cacheOp int
	src     update.Source
	rc      rolloutCache
	e       *rolloutEngine
}

func selfReportFor(running string) *fleet.UpdateReport {
	return &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: running}
}

func newRolloutHarness(t *testing.T, mutate func(*rolloutState)) *rolloutHarness {
	t.Helper()
	dir := t.TempDir()
	h := &rolloutHarness{t: t, dir: dir, now: time.Unix(1_800_000_000, 0), cache: &fakeRolloutCache{cached: true}, states: map[string]string{}, self: selfReportFor("0.5.0")}
	h.src = update.DirSource{Dir: dir}
	h.rc = h.cache
	h.store = openRolloutStore(filepath.Join(dir, "rollout.json"))
	if err := h.store.Mutate(func(st *rolloutState) error {
		st.Settings.IncludeMaster = false
		if mutate != nil {
			mutate(st)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.e = h.build(h.store)
	return h
}

func (h *rolloutHarness) build(store *rolloutStore) *rolloutEngine {
	return newRolloutEngine(rolloutDeps{
		store: store,
		cache: func() (rolloutCache, error) { h.cacheOp++; return h.rc, nil },
		nodes: func() []fleet.Node { return h.nodes },
		link:  func(id string) string { return h.states[id] },
		push: func(id string, f fleet.Frame) bool {
			h.pushed = append(h.pushed, rolloutPush{id, f})
			return true
		},
		audit: func(actor, action, target, detail string, _ int64) {
			h.audits = append(h.audits, action+"|"+target+"|"+detail)
		},
		selfReport: func() *fleet.UpdateReport { return h.self },
		selfName:   func() string { return "master" },
		applySelf: func(version, origin string) error {
			if a := store.Snapshot().Active; a == nil || a.Self == nil || a.Self.State != rollout.NodeApplying {
				h.t.Errorf("apply-self ran before the applying state was persisted: %+v", a)
			}
			h.applied = append(h.applied, version+"|"+origin)
			return nil
		},
		source:     func() update.Source { return h.src },
		keys:       testKeys(),
		checkEvery: func() time.Duration { return 24 * time.Hour },
		now:        func() time.Time { return h.now },
		log:        funcLog(h.t.Logf),
		async:      func(f func()) { f() },
		start:      h.now,
	})
}

func (h *rolloutHarness) addNode(id, name string, tags ...string) {
	h.nodes = append(h.nodes, fleet.Node{ID: id, Name: name, Tags: tags})
	h.states[id] = "online"
}

func (h *rolloutHarness) report(id, running string) {
	h.e.Observe(id, h.now, &fleet.LiveUpdate{Update: &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "stable", Accept: true, Running: running}})
}

func (h *rolloutHarness) tickAfter(d time.Duration) {
	h.now = h.now.Add(d)
	h.e.Tick(h.now)
}

func (h *rolloutHarness) active() *rollout.Rollout { return h.store.Snapshot().Active }

func (h *rolloutHarness) offersTo(id string) int {
	n := 0
	for _, p := range h.pushed {
		if p.node == id && p.frame.Type == fleet.FrameUpdateOffer {
			n++
		}
	}
	return n
}

func TestRolloutEngineOffersAndPersistsFirst(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.addNode("n2", "beta")
	h.report("n1", "0.5.0")
	h.report("n2", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	a := h.active()
	if a == nil || a.Nodes["n1"].State != rollout.NodeOffered {
		t.Fatalf("active = %+v", a)
	}
	if len(h.pushed) != 1 || h.pushed[0].node != "n1" || h.pushed[0].frame.Type != fleet.FrameUpdateOffer {
		t.Fatalf("pushed = %+v", h.pushed)
	}
	var d fleet.UpdateOfferData
	if err := json.Unmarshal(h.pushed[0].frame.Data, &d); err != nil {
		t.Fatal(err)
	}
	if d.RolloutID != a.ID || d.Version != "0.5.1" || d.Expires <= h.now.Unix() {
		t.Fatalf("offer data = %+v", d)
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), rollout.EventOffer+"|n1") {
		t.Fatalf("audits = %v", h.audits)
	}
}

func TestRolloutEngineNoPushWhenPersistFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(h.dir, 0o700) })
	h.tickAfter(time.Second)
	if len(h.pushed) != 0 {
		t.Fatalf("pushed despite a failed persist: %+v", h.pushed)
	}
	os.Chmod(h.dir, 0o700)
	h.tickAfter(time.Second)
	if len(h.pushed) != 1 {
		t.Fatalf("not pushed after the store recovered: %+v", h.pushed)
	}
}

func TestRolloutEngineWaitsReportGrace(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(5 * time.Second)
	if len(h.pushed) != 0 || h.active().Phase != rollout.PhaseWaiting {
		t.Fatalf("acted before any report: %+v %v", h.active(), h.pushed)
	}
	h.report("n1", "0.5.0")
	h.tickAfter(time.Second)
	if h.offersTo("n1") != 1 {
		t.Fatalf("no offer once every node reported: %+v", h.pushed)
	}
}

func TestRolloutEngineActsAfterGraceWithoutReport(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(rolloutReportGrace + time.Second)
	if a := h.active(); a.Phase == rollout.PhaseWaiting || a.Nodes["n1"].Skip != rollout.SkipUnsupported {
		t.Fatalf("an old child (no report) must be skipped as unsupported: %+v", a)
	}
}

func TestRolloutEngineObserveKeepsReportWithoutUpdate(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.e.Observe("n1", h.now, nil)
	h.e.Observe("n1", h.now, &fleet.LiveUpdate{})
	in := h.e.inputs(h.store.Snapshot())
	for _, n := range in.Nodes {
		if n.ID == "n1" && (n.Report == nil || n.Report.Running != "0.5.0") {
			t.Fatalf("report lost: %+v", n)
		}
	}
}

func TestRolloutEnginePauseCancelsUnstartedOffers(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	if err := h.e.Pause("hold on", "op"); err != nil {
		t.Fatal(err)
	}
	last := h.pushed[len(h.pushed)-1]
	if last.node != "n1" || last.frame.Type != fleet.FrameUpdateCancel {
		t.Fatalf("last frame = %+v", last)
	}
	if !h.active().Paused {
		t.Fatal("not paused")
	}
}

func TestRolloutEngineOnConnectRepushesOutstandingOffer(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	before := h.offersTo("n1")
	h.e.OnConnect("n1")
	if h.offersTo("n1") != before+1 {
		t.Fatalf("offers = %d, want %d", h.offersTo("n1"), before+1)
	}
	h.e.OnConnect("other")
	if h.offersTo("other") != 0 {
		t.Fatal("offer pushed to a node without one")
	}
}

func TestRolloutEngineEnsuresCacheWhenMissing(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.cache.cached = false
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	if len(h.cache.ensured) != 1 || h.cache.ensured[0] != "0.5.1" {
		t.Fatalf("ensured = %v", h.cache.ensured)
	}
	if got := h.cache.arches[0]; len(got) == 0 {
		t.Fatalf("no arches requested")
	}
	if h.active().Phase != rollout.PhaseWaiting {
		t.Fatal("started before the release was cached")
	}
	h.tickAfter(time.Second)
	if h.offersTo("n1") != 1 {
		t.Fatalf("no offer once cached: %+v", h.pushed)
	}
}

func TestRolloutEngineMasterStageAppliesSelf(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.IncludeMaster = true })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	r, err := h.e.Create("0.5.1", "stable", "op", false)
	if err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	if len(h.applied) != 1 || h.applied[0] != "0.5.1|fleet:"+r.ID {
		t.Fatalf("applied = %v", h.applied)
	}
	if h.offersTo("n1") != 0 {
		t.Fatal("a node was offered before the master finished")
	}
}

func resumedSelfStage(t *testing.T, selfRep *fleet.UpdateReport) (*rolloutHarness, *rollout.Rollout) {
	t.Helper()
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Settings.IncludeMaster = true
		st.Active = &rollout.Rollout{
			ID: "r1", Version: "0.5.1", Channel: "stable", Phase: rollout.PhaseMaster, StartedAt: 1,
			Nodes:   map[string]*rollout.NodeRecord{"n1": {State: rollout.NodePending}},
			Batches: [][]string{{"n1"}},
			Self:    &rollout.SelfRecord{State: rollout.NodeApplying, StartedAt: 1_799_999_000, BaseAt: 100},
		}
	})
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.self = selfRep
	h.tickAfter(rolloutReportGrace + time.Second)
	return h, h.active()
}

func TestRolloutEngineResumeSelfPending(t *testing.T) {
	rep := selfReportFor("0.5.0")
	rep.Pending = &fleet.UpdatePendingReport{Version: "0.5.1", Origin: "fleet:r1"}
	h, a := resumedSelfStage(t, rep)
	if len(h.applied) != 0 || a.Self.State != rollout.NodeApplying {
		t.Fatalf("applied %v self %+v", h.applied, a.Self)
	}
}

func TestRolloutEngineResumeSelfCommitted(t *testing.T) {
	rep := selfReportFor("0.5.1")
	rep.Last = &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "committed", At: 200, Origin: "fleet:r1"}
	h, a := resumedSelfStage(t, rep)
	if len(h.applied) != 0 || a.Self.State != rollout.NodeSoaking {
		t.Fatalf("applied %v self %+v", h.applied, a.Self)
	}
}

func TestRolloutEngineResumeSelfRolledBack(t *testing.T) {
	rep := selfReportFor("0.5.0")
	rep.Last = &fleet.UpdateResultReport{Version: "0.5.1", From: "0.5.0", Outcome: "rolled_back", Detail: "crash", At: 200, Origin: "fleet:r1"}
	h, a := resumedSelfStage(t, rep)
	if len(h.applied) != 0 || a.Self.State != rollout.NodeFailed || !a.Paused {
		t.Fatalf("applied %v active %+v self %+v", h.applied, a, a.Self)
	}
	if h.offersTo("n1") != 0 {
		t.Fatal("a node was offered after the master rolled back")
	}
}

func TestRolloutEngineResumeAfterCrashBeforeApply(t *testing.T) {
	h, a := resumedSelfStage(t, selfReportFor("0.5.0"))
	if len(h.applied) != 1 || h.applied[0] != "0.5.1|fleet:r1" {
		t.Fatalf("apply not re-run: %v (self %+v)", h.applied, a.Self)
	}
	h.tickAfter(time.Second)
	if len(h.applied) != 1 {
		t.Fatalf("apply re-run twice: %v", h.applied)
	}
}

func TestRolloutEngineBusySlotRetriesSelfStage(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.IncludeMaster = true })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	busy := true
	h.e.d.applySelf = func(version, origin string) error {
		if busy {
			return errUpdateAlreadyRunning
		}
		h.applied = append(h.applied, version)
		return nil
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	if s := h.active().Self.State; s != rollout.NodePending {
		t.Fatalf("self state after busy = %s", s)
	}
	busy = false
	h.tickAfter(time.Second)
	if len(h.applied) != 1 {
		t.Fatalf("applied = %v", h.applied)
	}
}

func TestRolloutEngineInertStoreDoesNothing(t *testing.T) {
	h := newRolloutHarness(t, nil)
	bad := filepath.Join(h.dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := h.build(openRolloutStore(bad))
	h.addNode("n1", "alpha")
	e.Observe("n1", h.now, &fleet.LiveUpdate{Update: selfReportFor("0.5.0")})
	if _, err := e.Create("0.5.1", "stable", "op", false); err == nil {
		t.Fatal("create succeeded on an inert store")
	}
	e.Tick(h.now.Add(time.Minute))
	if len(h.pushed) != 0 || h.cacheOp != 0 {
		t.Fatalf("inert engine acted: %v cacheOps %d", h.pushed, h.cacheOp)
	}
}

func TestRolloutEngineModeOffIsInert(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.Mode = rollout.ModeOff })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err == nil {
		t.Fatal("create succeeded with mode off")
	}
	h.tickAfter(time.Minute)
	if len(h.pushed) != 0 || h.cacheOp != 0 {
		t.Fatalf("mode off acted: %v cacheOps %d", h.pushed, h.cacheOp)
	}
}

func TestRolloutEngineCreateRules(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Pin = "0.5.1" })
	if _, err := h.e.Create("0.5.2", "stable", "op", false); err == nil {
		t.Fatal("create above the pin succeeded")
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err == nil {
		t.Fatal("second active rollout accepted")
	}
}

func TestRolloutEngineAbortArchives(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatal(err)
	}
	h.tickAfter(time.Second)
	if err := h.e.Abort("op"); err != nil {
		t.Fatal(err)
	}
	st := h.store.Snapshot()
	if st.Active != nil || len(st.History) != 1 || st.History[0].Outcome != rollout.PhaseAborted {
		t.Fatalf("state = %+v", st)
	}
	if h.pushed[len(h.pushed)-1].frame.Type != fleet.FrameUpdateCancel {
		t.Fatal("offer not cancelled on abort")
	}
}

func TestRolloutTagRegexMatchesFleet(t *testing.T) {
	for _, tag := range []string{"canary", "a", "A", "-x", "x-", "a_b", "a.b", "a b", "", strings.Repeat("a", 32), strings.Repeat("a", 33), "0day", "tag:x", "é"} {
		s := rollout.DefaultSettings()
		s.CanaryTag = tag
		err := s.Validate(rollout.Limits{})
		if (err == nil) != fleet.ValidTag(tag) {
			t.Errorf("tag %q: rollout accepts=%v fleet accepts=%v", tag, err == nil, fleet.ValidTag(tag))
		}
	}
}

func TestRolloutSetSettingsValidatesAndAudits(t *testing.T) {
	h := newRolloutHarness(t, nil)
	s := rollout.DefaultSettings()
	s.Mode = rollout.ModeAuto
	s.BatchSize = "2"
	if err := h.e.SetSettings(s, "op"); err != nil {
		t.Fatal(err)
	}
	if got := h.store.Snapshot().Settings; got.Mode != rollout.ModeAuto || got.BatchSize != "2" {
		t.Fatalf("settings = %+v", got)
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), "fleet.rollout.settings|settings") {
		t.Fatalf("audits = %v", h.audits)
	}
	bad := s
	bad.BatchSize = "0"
	if err := h.e.SetSettings(bad, "op"); err == nil {
		t.Fatal("invalid settings accepted")
	}
	if h.store.Snapshot().Settings.BatchSize != "2" {
		t.Fatal("invalid settings changed the store")
	}
}

func TestRolloutSetSettingsEnforcesProductionMinimums(t *testing.T) {
	if e2eHooksEnabled {
		t.Skip("testkeys build may lower the minimums")
	}
	t.Setenv("TRINETRA_E2E_ROLLOUT_MIN_SOAK", "5s")
	h := newRolloutHarness(t, nil)
	s := rollout.DefaultSettings()
	s.Soak, s.CanarySoak = rollout.Duration(5*time.Second), rollout.Duration(10*time.Second)
	if err := h.e.SetSettings(s, "op"); err == nil {
		t.Fatal("a soak under one minute was accepted in a default build")
	}
}
