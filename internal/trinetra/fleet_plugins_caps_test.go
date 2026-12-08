package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func (fx *pusherFixture) addProvider(t *testing.T, unverified bool) []byte {
	t.Helper()
	data := []byte("provider-bytes")
	path := filepath.Join(t.TempDir(), "up.tar.gz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fx.lc.installed["up"] = plugin.Status{Installed: plugin.Installed{ID: "up", Version: "0.3.0", Trust: plugin.TrustVerified,
		State: plugin.StateEnabled, PackageSHA256: shaOf(data), Manifest: plugin.Manifest{ID: "up", Permissions: []plugin.Permission{"metrics.read"}}}}
	fx.lc.pkgs["up"] = plugin.PackageInfo{ID: "up", Version: "0.3.0", Path: path, SHA256: shaOf(data), Size: int64(len(data)), Trust: plugin.TrustVerified}
	xp := fx.lc.installed["xp"]
	xp.Requires = []plugin.RequirementStatus{{Capability: "checks@1", Provider: "up", State: plugin.ReqBound, Unverified: unverified}}
	fx.lc.installed["xp"] = xp
	return data
}

func TestPushIncludesProviderDeps(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	data := fx.addProvider(t, false)
	if _, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "cli"}); err != nil {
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
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli", Permissions: []plugin.Permission{"metrics.read"}}}
	o := fleet.PluginOffer{ID: "x", Version: "1.0.0", SHA256: shaOf(root), Size: int64(len(root)), Trust: plugin.TrustVerified,
		Consent: plugin.ConsentRecord{Actor: "root", Via: "cli", Permissions: []plugin.Permission{"metrics.write"}}, Deps: []fleet.PluginOffer{d}}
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
