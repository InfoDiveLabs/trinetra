package trinetra

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	placeSection = manifest.SlotDecl{Slot: manifest.SlotContainerSection, ID: "recent", Title: "Recent actions"}
	placeStat    = manifest.SlotDecl{Slot: manifest.SlotDashboardStat, ID: "down", Title: "Checks down"}
)

func placedManifest(version string, slots ...manifest.SlotDecl) manifest.Manifest {
	return manifest.Manifest{Schema: 1, ID: "demo", Name: "Demo", Version: version, Publisher: "Acme", Description: "d", HostAPI: "^1.5",
		Permissions: []manifest.Permission{manifest.PermMetricsRead},
		Binaries:    []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("a", 64), Size: 1}},
		Contributes: manifest.Contributes{Slots: slots}}
}

type placeHost struct{}

func (placeHost) Register(string, []manifest.Permission, bool) (string, error) { return "tok", nil }
func (placeHost) Unregister(string)                                            {}
func (placeHost) NotifyConfig(string, protocol.ConfigResponse)                 {}
func (placeHost) ValidateConfig(string, map[string]json.RawMessage) (manifest.FieldErrors, error) {
	return nil, nil
}
func (placeHost) Health(string) plugin.Health                 { return plugin.Health{} }
func (placeHost) ResolveAll(string, string)                   {}
func (placeHost) HostSocket() string                          { return "" }
func (placeHost) ResetHello(string)                           {}
func (placeHost) HelloRefusal(id string) error                { return nil }
func (placeSup) Stop(string) error                            { return nil }
func (placeSup) Running(string) (bool, int)                   { return true, 0 }
func (placeSup) Start(plugin.Installed, string, string) error { return nil }

type placeSup struct{}

func newPlacementManager(t *testing.T) *pluginrt.Manager {
	t.Helper()
	root := t.TempDir()
	store, err := pluginrt.OpenStore(filepath.Join(root, "state"), filepath.Join(root, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	return pluginrt.NewManager(pluginrt.Deps{
		Store: store, Host: func() plugin.HostRegistry { return placeHost{} }, Supervisor: placeSup{},
		AllowUnverified: func() bool { return true }, CoreVersion: "1.0.0", GOOS: "linux", GOARCH: "amd64", Now: time.Now,
		Validate: manifest.ValidateValues, Coerce: manifest.CoerceStrings, WithDefaults: manifest.WithDefaults, Redact: manifest.Redact,
		Log: funcLog(nil),
	})
}

func buildPlacedPackage(t *testing.T, m manifest.Manifest) (data []byte, filled manifest.Manifest) {
	t.Helper()
	dir := t.TempDir()
	build := filepath.Join(dir, "build")
	bin := filepath.Join(build, filepath.FromSlash(manifest.BinaryPath("linux", "amd64", m.ID)))
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "plugin.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if filled, err = pack.FillHashes(build, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "pkg.tar.gz")
	if _, _, err := regtool.PackageUnsigned(build, "linux", "amd64", out); err != nil {
		t.Fatal(err)
	}
	if data, err = os.ReadFile(out); err != nil {
		t.Fatal(err)
	}
	return data, filled
}

func placementOffer(data []byte, m manifest.Manifest, digestOf manifest.Manifest) fleet.PluginOffer {
	sha := shaOf(data)
	return fleet.PluginOffer{ID: m.ID, Version: m.Version, SHA256: sha, Size: int64(len(data)), Trust: plugin.TrustUnverified,
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli", Version: m.Version, Permissions: m.Permissions, Unverified: true, Nodes: []string{"child"},
			Digest: plugin.ConsentDigest(digestOf, digestOf.Permissions, sha)}}
}

func withoutSlots(m manifest.Manifest) manifest.Manifest {
	m.Contributes.Slots = nil
	return m
}

func TestChildRefusesPushWithoutPlacementConsent(t *testing.T) {
	mgr := newPlacementManager(t)
	c := newPluginChild(func() plugin.Lifecycle { return mgr }, func() plugin.Registry { return nil },
		func() bool { return true }, func() bool { return false }, "master-1", t.TempDir(), funcLog(nil))
	push := func(o fleet.PluginOffer, data []byte) error {
		var offs []int64
		return c.installOne(context.Background(), o, o.SHA256, sliceFetcher(data, 4096, &offs))
	}

	data, m := buildPlacedPackage(t, placedManifest("1.0.0", placeSection))
	if err := push(placementOffer(data, m, withoutSlots(m)), data); err == nil || !strings.Contains(err.Error(), "consent digest") {
		t.Fatalf("offer digest without placements: %v", err)
	}
	if st, _ := mgr.Get("demo"); st.State == plugin.StateEnabled {
		t.Fatalf("enabled without placement consent: %+v", st.Installed)
	}
	if err := push(placementOffer(data, m, m), data); err != nil {
		t.Fatal(err)
	}
	st, _ := mgr.Get("demo")
	if st.State != plugin.StateEnabled || !reflect.DeepEqual(st.GrantedPlacements, []string{"section container recent"}) {
		t.Fatalf("after push: %+v", st.Installed)
	}

	data2, m2 := buildPlacedPackage(t, placedManifest("1.1.0", placeSection, placeStat))
	if err := push(placementOffer(data2, m2, withoutSlots(m2)), data2); err == nil || !strings.Contains(err.Error(), "consent digest") {
		t.Fatalf("pushed update adding a placement with a stale digest: %v", err)
	}
	st, _ = mgr.Get("demo")
	if st.Version != "1.0.0" || st.State != plugin.StateEnabled || st.Pending == nil || !reflect.DeepEqual(st.Pending.NewPlacements, []string{"stat dashboard down"}) {
		t.Fatalf("refused update must leave 1.0.0 running and the update pending: %+v", st.Installed)
	}
	if err := push(placementOffer(data2, m2, m2), data2); err != nil {
		t.Fatal(err)
	}
	st, _ = mgr.Get("demo")
	if st.Version != "1.1.0" || st.Pending != nil || !reflect.DeepEqual(st.GrantedPlacements, []string{"section container recent", "stat dashboard down"}) {
		t.Fatalf("after consented update: %+v", st.Installed)
	}
}

func placedCLIStatus() plugin.Status {
	m := placedManifest("1.0.0", placeSection, placeStat)
	return plugin.Status{Installed: plugin.Installed{ID: "demo", Version: "1.0.0", Trust: plugin.TrustVerified, Manifest: m, PackageSHA256: strings.Repeat("b", 64)}}
}

func TestEnableCLINeedsConsentDigestForPlacements(t *testing.T) {
	f := &fakePluginMgr{status: placedCLIStatus()}
	digest := plugin.ConsentDigest(f.status.Manifest, f.status.Manifest.Permissions, f.status.PackageSHA256)
	code, out, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=metrics.read")
	if code != 1 || !strings.Contains(errOut, "--consent "+digest) || len(f.enabled) != 0 {
		t.Fatalf("accept without digest: %d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "Appears in:") || !strings.Contains(out, "Container details: Recent actions section") || !strings.Contains(out, "Dashboard: Checks down tile") {
		t.Fatalf("placements not shown: %q", out)
	}
	if code, _, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=metrics.read", "--consent="+digest); code != 0 || len(f.enabled) != 1 || f.enabled[0].ConsentDigest != digest {
		t.Fatalf("with digest: %d %q %+v", code, errOut, f.enabled)
	}
	f.enabled = nil
	code, out, _ = runPluginCmd(t, f, "y\n", "enable", "demo")
	if code != 0 || len(f.enabled) != 1 || f.enabled[0].ConsentDigest != digest || !strings.Contains(out, "Dashboard: Checks down tile") {
		t.Fatalf("interactive: %q %+v", out, f.enabled)
	}
}

func TestInfoCLIListsPlacements(t *testing.T) {
	f := &fakePluginMgr{status: placedCLIStatus()}
	code, out, _ := runPluginCmd(t, f, "", "info", "demo")
	if code != 0 || !strings.Contains(out, "Appears in:") || !strings.Contains(out, "Container details: Recent actions section") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestUpdateCLIShowsNewPlacements(t *testing.T) {
	f := &fakePluginMgr{updates: []plugin.UpdateResult{
		{ID: "a", From: "1.0.0", To: "1.1.0", Pending: true, NeedsPlacements: []string{"stat dashboard down"}},
		{ID: "b", From: "1.0.0", To: "2.0.0", Pending: true, NeedsConsent: []manifest.Permission{manifest.PermNetOutbound}, NeedsPlacements: []string{"section container recent"}},
	}}
	code, out, _ := runPluginCmd(t, f, "", "update", "--all")
	if code != 0 || !strings.Contains(out, "a 1.0.0 -> 1.1.0: run: trinetra plugin enable a (new placements: stat dashboard down)") ||
		!strings.Contains(out, "run: trinetra plugin enable b (new permissions: net.outbound; new placements: section container recent)") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestConfirmPushListsPlacementsOnce(t *testing.T) {
	prev := stdout
	t.Cleanup(func() { stdout = prev })
	for _, trust := range []plugin.Trust{plugin.TrustVerified, plugin.TrustUnverified} {
		var out bytes.Buffer
		stdout = &out
		st := placedCLIStatus()
		st.Trust = trust
		var req plugin.PushRequest
		in := pushPrompter{r: bufio.NewReader(strings.NewReader("y\ny\ny\n"))}
		if err := confirmPush(in, st, "web1", "", false, &req); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), "Container details: Recent actions section") != 1 || strings.Count(out.String(), "Dashboard: Checks down tile") != 1 {
			t.Fatalf("%s: placements not listed once:\n%s", trust, out.String())
		}
	}
}

func TestPushedProviderDetailsListPlacements(t *testing.T) {
	got := scopeDetails(placedManifest("1.0.0", placeSection))
	if !reflect.DeepEqual(got, []string{"appears in Container details: Recent actions section"}) {
		t.Fatalf("%q", got)
	}
	if got := scopeDetails(withoutSlots(placedManifest("1.0.0"))); got != nil {
		t.Fatalf("%q", got)
	}
}

func TestUnverifiedEnableAsksAfterShowingPlacements(t *testing.T) {
	st := placedCLIStatus()
	st.Trust = plugin.TrustUnverified
	st.Manifest.Permissions = nil
	for _, c := range []struct {
		stdin string
		ok    bool
	}{{"yes\nn\n", false}, {"yes\n", false}, {"yes\ny\n", true}} {
		f := &fakePluginMgr{status: st}
		code, out, _ := runPluginCmd(t, f, c.stdin, "enable", "demo")
		shown, ask := strings.Index(out, "Dashboard: Checks down tile"), strings.LastIndex(out, "[y/N]")
		if shown < 0 || ask < shown {
			t.Fatalf("%q: placements must print before the last prompt: %q", c.stdin, out)
		}
		if got := code == 0 && len(f.enabled) == 1; got != c.ok {
			t.Fatalf("%q: code %d enabled %d", c.stdin, code, len(f.enabled))
		}
	}
}

func TestInstallCLIListsProviderPlacements(t *testing.T) {
	f := &fakePluginMgr{status: placedCLIStatus(), plan: plugin.InstallPlan{Steps: []plugin.PlanStep{
		{ID: "up", Name: "Up", Version: "1.0.0", Provides: []string{"checks@1"}, Placements: []string{"Dashboard: Checks down tile"}},
		{ID: "demo", Name: "Demo", Version: "1.0.0"}}}}
	_, out, _ := runPluginCmd(t, f, "n\n", "install", "demo")
	if !strings.Contains(out, "appears in: Dashboard: Checks down tile") {
		t.Fatalf("%q", out)
	}
}

func TestChildRefusesLegacyPluginWithSectionsOnOldDigest(t *testing.T) {
	mgr := newPlacementManager(t)
	c := newPluginChild(func() plugin.Lifecycle { return mgr }, func() plugin.Registry { return nil },
		func() bool { return true }, func() bool { return false }, "master-1", t.TempDir(), funcLog(nil))
	m14 := placedManifest("1.0.0", placeSection)
	m14.HostAPI = "^1.4"
	data, m := buildPlacedPackage(t, m14)
	push := func(o fleet.PluginOffer) error {
		var offs []int64
		return c.installOne(context.Background(), o, o.SHA256, sliceFetcher(data, 4096, &offs))
	}
	if got, old := plugin.ConsentDigest(m, m.Permissions, "x"), plugin.ConsentDigest(withoutSlots(m), m.Permissions, "x"); got == old {
		t.Fatal("a ^1.4 plugin with a section must have a different digest than before placements were counted")
	}
	if err := push(placementOffer(data, m, withoutSlots(m))); err == nil || !strings.Contains(err.Error(), "consent digest") {
		t.Fatalf("push with the older master's digest: %v", err)
	}
	if st, _ := mgr.Get("demo"); st.State == plugin.StateEnabled {
		t.Fatalf("enabled on a mismatched digest: %+v", st.Installed)
	}
	if err := push(placementOffer(data, m, m)); err != nil {
		t.Fatal(err)
	}
}
