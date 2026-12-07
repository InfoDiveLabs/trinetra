package trinetra

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/update/updatetest"
)

type pointerRelSource struct {
	mu       sync.Mutex
	pointers map[string]string
	releases map[string]*recSource
	asked    []string
	at       time.Time
}

func (s *pointerRelSource) ReleaseAsset(ctx context.Context, version, name string) (io.ReadCloser, error) {
	s.mu.Lock()
	r := s.releases[version]
	s.mu.Unlock()
	if r == nil {
		return nil, update.ErrNotFound
	}
	return r.ReleaseAsset(ctx, version, name)
}

func (s *pointerRelSource) ChannelAsset(_ context.Context, name string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.asked = append(s.asked, name)
	s.mu.Unlock()
	ch, sig := strings.CutSuffix(name, ".sig")
	ch = strings.TrimSuffix(ch, ".json")
	v, ok := s.pointers[ch]
	if !ok {
		return nil, update.ErrNotFound
	}
	now := s.at
	p, psig := ptrFor(ch, v, now.Add(-time.Hour), now.Add(24*time.Hour))
	if sig {
		return io.NopCloser(bytes.NewReader(psig)), nil
	}
	return io.NopCloser(bytes.NewReader(p)), nil
}

func (s *pointerRelSource) channelAsks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

func checkArches() []string { return uniqueArches("amd64", "arm64", runtime.GOARCH, "arm") }

func uniqueArches(in ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range in {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

func newPointerSource(t *testing.T, at time.Time, pointers map[string]string) *pointerRelSource {
	t.Helper()
	s := &pointerRelSource{at: at, pointers: pointers, releases: map[string]*recSource{}}
	for _, v := range pointers {
		s.releases[v] = multiArchRelease(t, v, checkArches()...)
	}
	return s
}

func (h *rolloutHarness) realCache(t *testing.T) *releaseCache {
	t.Helper()
	c, err := OpenReleaseCache(filepath.Join(h.dir, "releases"), testKeys())
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return h.now }
	h.rc = c
	return c
}

func TestRolloutCheckFetchesOnlyChannelsInUse(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	src := newPointerSource(t, h.now, map[string]string{"stable": "0.5.1", "beta": "0.5.2"})
	h.src = src
	h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	for _, a := range src.channelAsks() {
		if strings.HasPrefix(a, "beta") {
			t.Fatalf("fetched a channel nobody uses: %v", src.channelAsks())
		}
	}
	rec := h.store.Snapshot().Channels["stable"]
	if rec.Version != "0.5.1" || rec.CheckedAt == 0 || rec.Error != "" {
		t.Fatalf("channel record = %+v", rec)
	}
}

func TestRolloutCheckCachesNeededArchesOnly(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	c := h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	if !c.Has("0.5.1", []string{"amd64", runtime.GOARCH}) {
		t.Fatal("needed arches not cached")
	}
	if c.Has("0.5.1", []string{"arm"}) {
		t.Fatal("cached an arch no node runs")
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), "fleet.release.cached|0.5.1") {
		t.Fatalf("audits = %v", h.audits)
	}
}

func TestRolloutCheckRecordsPerChannelErrors(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.addNode("n2", "beta")
	h.report("n1", "0.5.0")
	h.e.Observe("n2", h.now, &fleet.LiveUpdate{Update: &fleet.UpdateReport{Proto: 1, Arch: "amd64", Channel: "beta", Accept: true, Running: "0.5.0"}})
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	st := h.store.Snapshot()
	if st.Channels["stable"].Error != "" || st.Channels["stable"].Version != "0.5.1" {
		t.Fatalf("stable = %+v", st.Channels["stable"])
	}
	if st.Channels["beta"].Error == "" || st.Channels["beta"].CheckedAt == 0 {
		t.Fatalf("beta error not recorded: %+v", st.Channels["beta"])
	}
}

func TestRolloutCheckAutoCreatesAndManualDoesNot(t *testing.T) {
	for _, mode := range []string{rollout.ModeAuto, rollout.ModeManual} {
		t.Run(mode, func(t *testing.T) {
			h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.Mode = mode })
			h.addNode("n1", "alpha")
			h.report("n1", "0.5.0")
			h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
			h.realCache(t)
			if err := h.e.Check(context.Background(), "op"); err != nil {
				t.Fatal(err)
			}
			a := h.active()
			if mode == rollout.ModeAuto && (a == nil || a.Version != "0.5.1" || !a.Auto || a.CreatedBy != "auto") {
				t.Fatalf("auto: active = %+v", a)
			}
			if mode == rollout.ModeManual && a != nil {
				t.Fatalf("manual created a rollout: %+v", a)
			}
		})
	}
}

func TestRolloutCheckAutoSkipsAbortedVersion(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.Mode = rollout.ModeAuto })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.realCache(t)
	ctx := context.Background()
	if err := h.e.Check(ctx, "op"); err != nil {
		t.Fatal(err)
	}
	if a := h.active(); a == nil || a.Version != "0.5.1" {
		t.Fatalf("active = %+v", a)
	}
	if err := h.e.Abort("op"); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Check(ctx, "op"); err != nil {
		t.Fatal(err)
	}
	if a := h.active(); a != nil {
		t.Fatalf("auto restarted an aborted version: %+v", a)
	}
	if _, err := h.e.Create("0.5.1", "stable", "op", false); err != nil {
		t.Fatalf("explicit start refused: %v", err)
	}
}

func TestRolloutCheckAutoAllowsNewerThanAborted(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) {
		st.Settings.Mode = rollout.ModeAuto
		st.History = []RolloutSummary{{ID: "x", Version: "0.5.1", Channel: "stable", Outcome: rollout.PhaseAborted}}
	})
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.2"})
	h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	if a := h.active(); a == nil || a.Version != "0.5.2" {
		t.Fatalf("active = %+v", a)
	}
}

func TestRolloutCheckAutoRespectsPin(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.Mode = rollout.ModeAuto; st.Pin = "0.5.1" })
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	if a := h.active(); a == nil || a.Version != "0.5.1" {
		t.Fatalf("active = %+v", a)
	}
}

func TestRolloutCheckModeOffDoesNothing(t *testing.T) {
	h := newRolloutHarness(t, func(st *rolloutState) { st.Settings.Mode = rollout.ModeOff })
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.e.Tick(h.now.Add(time.Hour))
	if err := h.e.Check(context.Background(), "op"); err == nil {
		t.Fatal("check succeeded with mode off")
	}
	if h.cacheOp != 0 || len(h.src.(*pointerRelSource).channelAsks()) != 0 {
		t.Fatal("mode off touched the cache or the network")
	}
}

func TestRolloutCheckFollowsInterval(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	src := newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.src = src
	h.realCache(t)
	h.tickAfter(time.Second)
	first := len(src.channelAsks())
	if first == 0 {
		t.Fatal("no check on the first tick")
	}
	h.tickAfter(time.Hour)
	if len(src.channelAsks()) != first {
		t.Fatal("checked again inside the interval")
	}
	h.tickAfter(25 * time.Hour)
	if len(src.channelAsks()) != 2*first {
		t.Fatalf("no check after the interval: %d", len(src.channelAsks()))
	}
}

func TestRolloutCheckWaitsForReports(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	src := newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.src = src
	h.realCache(t)
	h.tickAfter(time.Second)
	if len(src.channelAsks()) != 0 {
		t.Fatal("checked before any node reported")
	}
}

func TestRolloutForcedCheckIgnoresInterval(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	src := newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	h.src = src
	h.realCache(t)
	for i := 0; i < 2; i++ {
		if err := h.e.Check(context.Background(), "op"); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(src.channelAsks()); n != 4 {
		t.Fatalf("asks = %d", n)
	}
}

func bundleFor(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range multiArchRelease(t, version, uniqueArches("amd64", runtime.GOARCH)...).files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRolloutImportReleaseVerifiesAndCaches(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	c := h.realCache(t)
	v, err := h.e.ImportRelease(context.Background(), bundleFor(t, "0.5.1"), "op")
	if err != nil || v != "0.5.1" {
		t.Fatalf("%q %v", v, err)
	}
	if !c.Has("0.5.1", []string{"amd64", runtime.GOARCH}) {
		t.Fatal("bundle not cached")
	}
	if !strings.Contains(strings.Join(h.audits, "\n"), "fleet.release.import|0.5.1") {
		t.Fatalf("audits = %v", h.audits)
	}
}

func TestRolloutImportReleaseRejectsTamperedBundle(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	c := h.realCache(t)
	dir := bundleFor(t, "0.5.1")
	if err := os.WriteFile(filepath.Join(dir, "trinetra-linux-amd64"), []byte("tampered!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.ImportRelease(context.Background(), dir, "op"); err == nil {
		t.Fatal("tampered bundle accepted")
	}
	if len(c.Versions()) != 0 {
		t.Fatalf("tampered bundle left in the cache: %v", c.Versions())
	}
}

func TestRolloutImportReleaseRejectsBadSignature(t *testing.T) {
	h := newRolloutHarness(t, nil)
	c := h.realCache(t)
	dir := bundleFor(t, "0.5.1")
	mb, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
	os.WriteFile(filepath.Join(dir, "manifest.ci.sig"), updatetest.NewTestSigner(9).SignRelease(mb), 0o644)
	if _, err := h.e.ImportRelease(context.Background(), dir, "op"); err == nil || len(c.Versions()) != 0 {
		t.Fatalf("err %v versions %v", err, c.Versions())
	}
}

func TestSourceFleetMasterCheckStoresPointerForRelay(t *testing.T) {
	h := newRolloutHarness(t, nil)
	h.addNode("n1", "alpha")
	h.report("n1", "0.5.0")
	h.src = newPointerSource(t, h.now, map[string]string{"stable": "0.5.1"})
	c := h.realCache(t)
	if err := h.e.Check(context.Background(), "op"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"stable.json", "stable.json.sig"} {
		rc, _, err := c.OpenChannel(n)
		if err != nil {
			t.Fatalf("%s not relayable: %v", n, err)
		}
		rc.Close()
	}
	if rec := h.store.Snapshot().Channels["stable"]; rec.Error != "" {
		t.Fatalf("record = %+v", rec)
	}
}
