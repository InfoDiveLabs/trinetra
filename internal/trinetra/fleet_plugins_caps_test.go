package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func (fx *pusherFixture) addProvider(t *testing.T, unverified bool) []byte {
	t.Helper()
	data := []byte("provider-bytes")
	path := filepath.Join(t.TempDir(), "up.tar.gz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fx.lc.installed["up"] = plugin.Status{Installed: plugin.Installed{ID: "up", Version: "0.3.0", Trust: plugin.TrustVerified,
		State: plugin.StateEnabled, PackageSHA256: shaOf(data), Manifest: manifest.Manifest{ID: "up", Permissions: []manifest.Permission{"metrics.read"}}}}
	fx.lc.pkgs["up"] = plugin.PackageInfo{ID: "up", Version: "0.3.0", Path: path, SHA256: shaOf(data), Size: int64(len(data)), Trust: plugin.TrustVerified}
	xp := fx.lc.installed["xp"]
	xp.Requires = []plugin.RequirementStatus{{Capability: "checks@1", Provider: "up", State: plugin.ReqBound, Unverified: unverified}}
	fx.lc.installed["xp"] = xp
	return data
}

func TestPushIncludesProviderDeps(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	data := fx.addProvider(t, false)
	if _, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "cli", DepsDigest: fx.digest(t)}); err != nil {
		t.Fatal(err)
	}
	var o fleet.PluginOffer
	if err := json.Unmarshal(fx.framesFor("n1", fleet.FramePluginOffer)[0].Data, &o); err != nil {
		t.Fatal(err)
	}
	if len(o.Deps) != 1 || o.Deps[0].ID != "up" || o.Deps[0].For != "checks@1" || o.Deps[0].SHA256 != shaOf(data) ||
		len(o.Deps[0].Consent.Permissions) != 1 || o.Deps[0].Consent.Actor != "root" {
		t.Fatalf("%+v", o.Deps)
	}
	rc, size, err := fx.p.Open("n1", shaOf(data))
	if err != nil || size != int64(len(data)) {
		t.Fatalf("dependency package not served: %v", err)
	}
	rc.Close()
	if _, _, err := fx.p.Open("n2", shaOf(data)); err == nil {
		t.Fatal("dependency package served to a node with no offer")
	}
	fx.p.OnConnect("n1")
	for _, f := range fx.framesFor("n1", fleet.FramePluginOffer)[1:] {
		var again fleet.PluginOffer
		json.Unmarshal(f.Data, &again)
		if again.For != "" {
			t.Fatal("dependency re-sent as a standalone offer")
		}
	}
}

func (fx *pusherFixture) digest(t *testing.T) string {
	t.Helper()
	pv, err := fx.p.Push(plugin.PushRequest{ID: "xp", Preview: true})
	if err != nil || pv.DepsDigest == "" || pv.DepsDigest != plugin.DepsDigest(pv.Deps) {
		t.Fatalf("%+v %v", pv, err)
	}
	return pv.DepsDigest
}

func TestPushRefusesWhenProviderChangedAfterPreview(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	fx.addProvider(t, false)
	old := fx.digest(t)
	for name, change := range map[string]func(){
		"package": func() {
			pk := fx.lc.pkgs["up"]
			pk.SHA256 = shaOf([]byte("newer provider"))
			fx.lc.pkgs["up"] = pk
		},
		"version": func() {
			st := fx.lc.installed["up"]
			st.Version = "0.4.0"
			fx.lc.installed["up"] = st
		},
		"consent": func() {
			st := fx.lc.installed["up"]
			st.Manifest.Permissions = []manifest.Permission{"metrics.read", "metrics.write"}
			fx.lc.installed["up"] = st
		},
	} {
		fx = newPusherFixture(t, plugin.TrustVerified)
		fx.addProvider(t, false)
		old = fx.digest(t)
		change()
		_, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "web", DepsDigest: old})
		if err == nil || !strings.Contains(err.Error(), "providers changed; review again") || len(fx.frames) != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestPushRefusesCommunityBoundProvider(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	fx.addProvider(t, true)
	_, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}})
	if err == nil || !strings.Contains(err.Error(), "community provider") || len(fx.frames) != 0 {
		t.Fatal(err)
	}
	fx = newPusherFixture(t, plugin.TrustVerified)
	fx.addProvider(t, false)
	xp := fx.lc.installed["xp"]
	xp.Requires[0].State = plugin.ReqUnbound
	fx.lc.installed["xp"] = xp
	if _, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}}); err == nil {
		t.Fatal("pushed a consumer with an unbound mandatory requirement")
	}
}

func multiFetcher(pkgs map[string][]byte) chunkFetcher {
	return func(_ context.Context, sha string, off int64) ([]byte, int64, error) {
		d := pkgs[sha]
		return d[off:], int64(len(d)), nil
	}
}

func depOfferFrame(t *testing.T, root, dep []byte) (fleet.Frame, chunkFetcher) {
	t.Helper()
	d := fleet.PluginOffer{ID: "up", Version: "0.3.0", SHA256: shaOf(dep), Size: int64(len(dep)), Trust: plugin.TrustVerified, For: "checks@1",
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli", Permissions: []manifest.Permission{"metrics.read"}}}
	o := fleet.PluginOffer{ID: "x", Version: "1.0.0", SHA256: shaOf(root), Size: int64(len(root)), Trust: plugin.TrustVerified,
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli", Permissions: []manifest.Permission{"metrics.write"}}, Deps: []fleet.PluginOffer{d}}
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return fleet.Frame{Type: fleet.FramePluginOffer, Data: b}, multiFetcher(map[string][]byte{shaOf(root): root, shaOf(dep): dep})
}

func TestChildInstallsDepsFirst(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	root, dep := []byte("root package bytes"), []byte("dep package bytes")
	f, fetch := depOfferFrame(t, root, dep)
	c.HandleFrame(f, fetch)
	c.wg.Wait()
	if len(lc.installs) != 2 || lc.installs[0].ExpectSHA256 != shaOf(dep) || lc.installs[1].ExpectSHA256 != shaOf(root) || !lc.installs[0].RequireVerified {
		t.Fatalf("%+v", lc.installs)
	}
}

func TestChildFailsWholeOfferWhenDepRefused(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installErrFn = func(r plugin.InstallRequest) error {
		if r.ExpectSHA256 == shaOf([]byte("dep package bytes")) {
			return errors.New("host_api too old")
		}
		return nil
	}
	c := newTestPluginChild(t, lc, false)
	f, fetch := depOfferFrame(t, []byte("root package bytes"), []byte("dep package bytes"))
	c.HandleFrame(f, fetch)
	c.wg.Wait()
	if len(lc.installs) != 1 {
		t.Fatalf("root installed after its dependency was refused: %+v", lc.installs)
	}
	var root fleet.PluginReport
	for _, r := range c.Reports() {
		if r.ID == "x" {
			root = r
		}
	}
	if root.Phase != phaseFailed || !strings.Contains(root.Error, "dependency up") || !strings.Contains(root.Error, "host_api too old") {
		t.Fatalf("%+v", c.Reports())
	}
}

func TestChildSkipsDepItAlreadyProvides(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["other"] = plugin.Status{Installed: plugin.Installed{ID: "other", Trust: plugin.TrustVerified, State: plugin.StateEnabled},
		Provides: []plugin.ProvideStatus{{Capability: "checks@1"}}}
	c := newTestPluginChild(t, lc, false)
	f, fetch := depOfferFrame(t, []byte("root package bytes"), []byte("dep package bytes"))
	c.HandleFrame(f, fetch)
	c.wg.Wait()
	if len(lc.installs) != 1 || lc.installs[0].ExpectSHA256 != shaOf([]byte("root package bytes")) {
		t.Fatalf("%+v", lc.installs)
	}
}

func TestChildRefusesUnverifiedDep(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, true)
	root, dep := []byte("root package bytes"), []byte("dep package bytes")
	f, fetch := depOfferFrame(t, root, dep)
	var o fleet.PluginOffer
	json.Unmarshal(f.Data, &o)
	o.Deps[0].Trust = plugin.TrustUnverified
	f.Data, _ = json.Marshal(o)
	c.HandleFrame(f, fetch)
	c.wg.Wait()
	if len(lc.installs) != 0 {
		t.Fatalf("%+v", lc.installs)
	}
}

func provStatus(id, version string, state plugin.State, sha string, minor int) plugin.Status {
	return plugin.Status{Installed: plugin.Installed{ID: id, Version: version, Trust: plugin.TrustVerified, State: state, PackageSHA256: sha},
		Provides: []plugin.ProvideStatus{{Capability: "checks@1", Minor: minor}}}
}

func runDepOffer(t *testing.T, lc *fleetFakeLifecycle, forRef string) *pluginChild {
	t.Helper()
	c := newTestPluginChild(t, lc, false)
	f, fetch := depOfferFrame(t, []byte("root package bytes"), []byte("dep package bytes"))
	var o fleet.PluginOffer
	json.Unmarshal(f.Data, &o)
	o.Deps[0].For = forRef
	f.Data, _ = json.Marshal(o)
	c.HandleFrame(f, fetch)
	c.wg.Wait()
	return c
}

func rootReport(c *pluginChild) fleet.PluginReport {
	for _, r := range c.Reports() {
		if r.ID == "x" {
			return r
		}
	}
	return fleet.PluginReport{}
}

func TestChildKeepsItsOwnNewerProvider(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["up"] = provStatus("up", "0.4.0", plugin.StateEnabled, "other-sha", 1)
	runDepOffer(t, lc, "checks@1.1")
	if len(lc.installs) != 1 || lc.installs[0].ExpectSHA256 != shaOf([]byte("root package bytes")) {
		t.Fatalf("overrode the node's provider: %+v", lc.installs)
	}
}

func TestChildDoesNotReenableDisabledProvider(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["up"] = provStatus("up", "0.3.0", plugin.StateInstalled, "other-sha", 0)
	c := runDepOffer(t, lc, "checks@1")
	r := rootReport(c)
	if len(lc.installs) != 0 || len(lc.enables) != 0 || r.Phase != phaseFailed || !strings.Contains(r.Error, "provider up is disabled on this node") {
		t.Fatalf("%+v %+v %+v", lc.installs, lc.enables, r)
	}
}

func TestChildNeverDowngradesProvider(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["up"] = provStatus("up", "0.5.0", plugin.StateEnabled, "other-sha", 0)
	c := runDepOffer(t, lc, "checks@1.2")
	if len(lc.installs) != 0 || rootReport(c).Phase != phaseFailed {
		t.Fatalf("%+v %+v", lc.installs, rootReport(c))
	}
}

func TestChildProviderMinorFloorIsChecked(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["other"] = provStatus("other", "1.0.0", plugin.StateEnabled, "o", 0)
	runDepOffer(t, lc, "checks@1.2")
	if len(lc.installs) != 2 {
		t.Fatalf("old provider satisfied a higher floor: %+v", lc.installs)
	}
	lc2 := newFleetFakeLifecycle()
	lc2.installed["other"] = provStatus("other", "1.0.0", plugin.StateEnabled, "o", 2)
	runDepOffer(t, lc2, "checks@1.2")
	if len(lc2.installs) != 1 {
		t.Fatalf("new enough provider ignored: %+v", lc2.installs)
	}
}

func TestChildNamesDepsLeftInstalledWhenRootFails(t *testing.T) {
	lc := newFleetFakeLifecycle()
	root := shaOf([]byte("root package bytes"))
	lc.installErrFn = func(r plugin.InstallRequest) error {
		if r.ExpectSHA256 == root {
			return errors.New("refused")
		}
		return nil
	}
	r := rootReport(runDepOffer(t, lc, "checks@1"))
	if r.Phase != phaseFailed || !strings.Contains(r.Error, "dependencies left installed: up") {
		t.Fatalf("%+v", r)
	}
}

func TestChildConcurrentOffersShareOneDepInstall(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	dep := []byte("shared dep bytes")
	mk := func(id string, data []byte) fleet.Frame {
		o := fleet.PluginOffer{ID: id, Version: "1.0.0", SHA256: shaOf(data), Size: int64(len(data)), Trust: plugin.TrustVerified,
			Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"},
			Deps: []fleet.PluginOffer{{ID: "up", Version: "0.3.0", SHA256: shaOf(dep), Size: int64(len(dep)), Trust: plugin.TrustVerified, For: "checks@1",
				Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}}}
		b, _ := json.Marshal(o)
		return fleet.Frame{Type: fleet.FramePluginOffer, Data: b}
	}
	a, b := []byte("root a bytes"), []byte("root b bytes")
	pkgs := map[string][]byte{shaOf(a): a, shaOf(b): b, shaOf(dep): dep}
	var mu sync.Mutex
	depFetches := 0
	fetch := func(ctx context.Context, sha string, off int64) ([]byte, int64, error) {
		if sha == shaOf(dep) {
			mu.Lock()
			depFetches++
			mu.Unlock()
			time.Sleep(150 * time.Millisecond)
		}
		d := pkgs[sha]
		return d[off:], int64(len(d)), nil
	}
	c.HandleFrame(mk("xa", a), fetch)
	c.HandleFrame(mk("xb", b), fetch)
	c.wg.Wait()
	depInstalls := 0
	for _, in := range lc.installs {
		if in.ExpectSHA256 == shaOf(dep) {
			depInstalls++
		}
	}
	if len(lc.installs) != 3 || depInstalls != 1 {
		t.Fatalf("installs %d, dep installs %d", len(lc.installs), depInstalls)
	}
	for _, r := range c.Reports() {
		if (r.ID == "xa" || r.ID == "xb") && r.Phase != phaseEnabled {
			t.Fatalf("%+v", r)
		}
	}
}

func TestPushPreviewListsDepsAndSendsNothing(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	fx.addProvider(t, false)
	res, err := fx.p.Push(plugin.PushRequest{ID: "xp", Preview: true})
	if err != nil || len(res.Deps) != 1 || res.Deps[0].ID != "up" || len(res.Deps[0].Permissions) != 1 || len(fx.frames) != 0 || len(res.Targets) != 0 {
		t.Fatalf("%+v %v %d", res, err, len(fx.frames))
	}
}

func TestPushRequiresConfirmedDeps(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	fx.addProvider(t, false)
	_, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "web"})
	if err == nil || !strings.Contains(err.Error(), "also installs") || len(fx.frames) != 0 {
		t.Fatalf("unconfirmed deps pushed: %v", err)
	}
	res, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "web", DepsDigest: fx.digest(t)})
	if err != nil || len(res.Deps) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(fx.audit)
	if !strings.Contains(string(b), "also installs up 0.3.0 (metrics.read)") {
		t.Fatalf("audit: %s", b)
	}
}

func TestChildRefusesToOverwriteLocalUnverifiedCopy(t *testing.T) {
	lc := newFleetFakeLifecycle()
	st := provStatus("up", "0.3.0", plugin.StateEnabled, "local-sha", 0)
	st.Trust = plugin.TrustUnverified
	lc.installed["up"] = st
	c := runDepOffer(t, lc, "checks@1")
	r := rootReport(c)
	if len(lc.installs) != 0 || r.Phase != phaseFailed || !strings.Contains(r.Error, "a different copy of up is installed on this node") {
		t.Fatalf("%+v %+v", lc.installs, r)
	}
}

func TestChildWaiterRetriesWhenSharedInstallWasCancelled(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	dep := []byte("shared dep bytes")
	d := fleet.PluginOffer{ID: "up", Version: "0.3.0", SHA256: shaOf(dep), Size: int64(len(dep)), Trust: plugin.TrustVerified, For: "checks@1",
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}
	started := make(chan struct{})
	blocking := func(ctx context.Context, sha string, off int64) ([]byte, int64, error) {
		close(started)
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() { _, err := c.installShared(ctxA, d, shaOf(dep), blocking); errA <- err }()
	<-started
	errB := make(chan error, 1)
	go func() {
		_, err := c.installShared(context.Background(), d, shaOf(dep), multiFetcher(map[string][]byte{shaOf(dep): dep}))
		errB <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader: %v", err)
	}
	if err := <-errB; err != nil {
		t.Fatalf("waiter: %v", err)
	}
	if len(lc.installs) != 1 {
		t.Fatalf("%+v", lc.installs)
	}
}

func TestChildTopLevelAndDependencyOfSameShaInstallOnce(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	up := []byte("provider bytes")
	root := []byte("consumer bytes")
	cons := fleet.PluginOffer{ID: "slo", Version: "1.0.0", SHA256: shaOf(root), Size: int64(len(root)), Trust: plugin.TrustVerified, Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"},
		Deps: []fleet.PluginOffer{{ID: "up", Version: "0.3.0", SHA256: shaOf(up), Size: int64(len(up)), Trust: plugin.TrustVerified, For: "checks@1", Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}}}
	top := fleet.PluginOffer{ID: "up", Version: "0.3.0", SHA256: shaOf(up), Size: int64(len(up)), Trust: plugin.TrustVerified, Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}
	pkgs := map[string][]byte{shaOf(up): up, shaOf(root): root}
	fetch := func(ctx context.Context, sha string, off int64) ([]byte, int64, error) {
		time.Sleep(100 * time.Millisecond)
		d := pkgs[sha]
		return d[off:], int64(len(d)), nil
	}
	for _, o := range []fleet.PluginOffer{cons, top} {
		b, _ := json.Marshal(o)
		c.HandleFrame(fleet.Frame{Type: fleet.FramePluginOffer, Data: b}, fetch)
	}
	c.wg.Wait()
	n := 0
	for _, in := range lc.installs {
		if in.ExpectSHA256 == shaOf(up) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("provider installed %d times", n)
	}
	for _, r := range c.Reports() {
		if r.Phase != phaseEnabled {
			t.Fatalf("%+v", c.Reports())
		}
	}
}

func TestChildSatisfiedDepIsNotReportedEnabledAndTopLevelOfferStillInstalls(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	up := []byte("provider bytes")
	root := []byte("consumer bytes")
	dep := fleet.PluginOffer{ID: "up", Version: "0.3.0", SHA256: shaOf(up), Size: int64(len(up)), Trust: plugin.TrustVerified, For: "checks@1", Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}
	cons := fleet.PluginOffer{ID: "slo", Version: "1.0.0", SHA256: shaOf(root), Size: int64(len(root)), Trust: plugin.TrustVerified, Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}, Deps: []fleet.PluginOffer{dep}}
	top := dep
	top.For = ""
	pkgs := map[string][]byte{shaOf(up): up, shaOf(root): root}
	gate := make(chan struct{})
	started := make(chan struct{}, 8)
	fetch := func(ctx context.Context, sha string, off int64) ([]byte, int64, error) {
		if sha == shaOf(up) {
			started <- struct{}{}
			<-gate
		}
		d := pkgs[sha]
		return d[off:], int64(len(d)), nil
	}
	send := func(o fleet.PluginOffer) {
		b, _ := json.Marshal(o)
		c.HandleFrame(fleet.Frame{Type: fleet.FramePluginOffer, Data: b}, fetch)
	}
	send(cons)
	<-started
	send(top)
	time.Sleep(100 * time.Millisecond)
	lc.mu.Lock()
	lc.installed["other"] = provStatus("other", "1.0.0", plugin.StateEnabled, "o", 0)
	lc.mu.Unlock()
	close(gate)
	c.wg.Wait()
	n := 0
	for _, in := range lc.installs {
		if in.ExpectSHA256 == shaOf(up) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("top-level offer inherited the skip: %d installs of the provider", n)
	}
	for _, r := range c.Reports() {
		if r.ID == "up" && r.Phase != phaseEnabled {
			t.Fatalf("%+v", r)
		}
	}
}

func TestChildSatisfiedDepReportsNoteNotEnabled(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.installed["other"] = provStatus("other", "1.0.0", plugin.StateEnabled, "o", 0)
	c := runDepOffer(t, lc, "checks@1")
	seen := false
	for _, r := range c.Reports() {
		if r.ID == "up" {
			seen = true
			if r.Phase == phaseEnabled || !strings.Contains(r.Error, "satisfied by other") {
				t.Fatalf("%+v", r)
			}
		}
	}
	if !seen {
		t.Fatal("no note for the satisfied dependency")
	}
}

func TestChildSameShaTopLevelAndDepDownloadOnce(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, false)
	up := []byte("provider bytes")
	root := []byte("consumer bytes")
	dep := fleet.PluginOffer{ID: "up", Version: "0.3.0", SHA256: shaOf(up), Size: int64(len(up)), Trust: plugin.TrustVerified, For: "checks@1", Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}}
	cons := fleet.PluginOffer{ID: "slo", Version: "1.0.0", SHA256: shaOf(root), Size: int64(len(root)), Trust: plugin.TrustVerified, Consent: plugin.ConsentRecord{Actor: "root", Via: "cli"}, Deps: []fleet.PluginOffer{dep}}
	top := dep
	top.For = ""
	pkgs := map[string][]byte{shaOf(up): up, shaOf(root): root}
	gate := make(chan struct{})
	var mu sync.Mutex
	downloads := 0
	fetch := func(ctx context.Context, sha string, off int64) ([]byte, int64, error) {
		if sha == shaOf(up) {
			mu.Lock()
			downloads++
			mu.Unlock()
			<-gate
		}
		d := pkgs[sha]
		return d[off:], int64(len(d)), nil
	}
	for _, o := range []fleet.PluginOffer{cons, top} {
		b, _ := json.Marshal(o)
		c.HandleFrame(fleet.Frame{Type: fleet.FramePluginOffer, Data: b}, fetch)
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	during := downloads
	mu.Unlock()
	close(gate)
	c.wg.Wait()
	if during != 1 || downloads != 1 {
		t.Fatalf("downloads while blocked %d, total %d", during, downloads)
	}
}
