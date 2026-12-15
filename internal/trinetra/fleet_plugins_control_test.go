package trinetra

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func controlPlugin(fx *pusherFixture, mutate func(*manifest.Manifest)) {
	st := fx.lc.installed["xp"]
	st.Manifest.Permissions = []manifest.Permission{manifest.PermDockerControl}
	if mutate != nil {
		mutate(&st.Manifest)
	}
	fx.lc.installed["xp"] = st
}

func lastOffer(t *testing.T, fx *pusherFixture, node string) fleet.PluginOffer {
	t.Helper()
	fs := fx.framesFor(node, fleet.FramePluginOffer)
	if len(fs) == 0 {
		t.Fatalf("no offer frame for %s", node)
	}
	var o fleet.PluginOffer
	if err := json.Unmarshal(fs[len(fs)-1].Data, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestPushCarriesTargets(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	controlPlugin(fx, nil)
	req := plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, Actor: "root", Via: "web",
		Targets: map[manifest.Permission][]string{manifest.PermDockerControl: {"web-*", "db"}}}
	if _, err := fx.p.Push(req); err != nil {
		t.Fatal(err)
	}
	if got := lastOffer(t, fx, "n1").Consent.Scope.Perms[manifest.PermDockerControl].Targets; !reflect.DeepEqual(got, []string{"web-*", "db"}) {
		t.Fatalf("targets = %v", got)
	}
	req.Targets = map[manifest.Permission][]string{manifest.PermDockerControl: {"web 1"}}
	if _, err := fx.p.Push(req); err == nil {
		t.Fatal("bad target pushed")
	}
	req.Targets = map[manifest.Permission][]string{manifest.PermHostPower: {"x"}}
	if _, err := fx.p.Push(req); err == nil {
		t.Fatal("target for a permission the plugin does not ask for")
	}
}

func TestPushUnverifiedHighNeedsTypedID(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustUnverified)
	controlPlugin(fx, nil)
	req := plugin.PushRequest{ID: "xp", Nodes: []string{"web-1"}, AcknowledgedRisk: true, Accepted: []manifest.Permission{manifest.PermDockerControl}}
	if _, err := fx.p.Push(req); err == nil || !strings.Contains(err.Error(), `type the plugin id "xp" to confirm`) {
		t.Fatalf("err = %v", err)
	}
	req.TypedID = "xp"
	if _, err := fx.p.Push(req); err != nil {
		t.Fatal(err)
	}
}

func TestPushSkipsNodesBelowMinTrinetra(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	controlPlugin(fx, func(m *manifest.Manifest) { m.MinTrinetra = "0.7.0" })
	fx.nodes = []fleet.Node{{ID: "n1", Name: "web-1", Version: "0.6.0"}, {ID: "n2", Name: "web-2", Version: "0.7.0"}}
	res, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1", "web-2"}, Actor: "root", Via: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fx.framesFor("n1", fleet.FramePluginOffer)) != 0 || len(fx.framesFor("n2", fleet.FramePluginOffer)) != 1 {
		t.Fatalf("frames = %+v", fx.frames)
	}
	want := "needs Trinetra 0.7.0 or newer (node runs 0.6.0)"
	var got plugin.NodeState
	for _, n := range res.Targets {
		if n.Node == "n1" {
			got = n
		}
	}
	if got.Phase != phaseFailed || got.Error != want {
		t.Fatalf("n1 = %+v", got)
	}
}

func controlOffer(t *testing.T, data []byte, targets map[manifest.Permission]manifest.PermScope) fleet.Frame {
	t.Helper()
	o := fleet.PluginOffer{ID: "x", Version: "1.0.0", SHA256: shaOf(data), Size: int64(len(data)), Trust: plugin.TrustVerified,
		Consent: plugin.ConsentRecord{Actor: "root", Via: "web", Version: "1.0.0", Permissions: []manifest.Permission{manifest.PermDockerControl},
			Scope: manifest.Scope{Perms: targets}}}
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return fleet.Frame{Type: fleet.FramePluginOffer, Data: b}
}

func TestChildRefusesPushedControlEarly(t *testing.T) {
	lc := newFleetFakeLifecycle()
	c := newTestPluginChild(t, lc, true)
	f := controlOffer(t, []byte("pkg"), nil)
	fetched := 0
	c.HandleFrame(f, func(ctx context.Context, sha string, off int64) ([]byte, int64, error) { fetched++; return nil, 0, nil })
	c.wg.Wait()
	r := c.Reports()
	if fetched != 0 || len(lc.installs) != 0 || len(r) != 1 || r[0].Phase != phaseFailed ||
		!strings.Contains(r[0].Error, "this node does not accept pushed plugins that can change the host (plugins.accept_pushed_control is false)") {
		t.Fatalf("fetched %d installs %d reports %+v", fetched, len(lc.installs), r)
	}
}

func TestChildInstallsPushedControlWhenAccepted(t *testing.T) {
	lc := newFleetFakeLifecycle()
	lc.enabled = false
	c := newPluginChild(func() plugin.Lifecycle { return lc }, func() plugin.Registry { return nil },
		func() bool { return true }, func() bool { return true }, "master-1", t.TempDir(), funcLog(nil))
	data := []byte("pkg")
	f := controlOffer(t, data, map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Targets: []string{"web-*"}}})
	var offs []int64
	c.HandleFrame(f, sliceFetcher(data, 64, &offs))
	c.wg.Wait()
	if len(lc.enables) != 1 {
		t.Fatalf("enables = %d, reports %+v", len(lc.enables), c.Reports())
	}
	en := lc.enables[0]
	if got := en.Targets[manifest.PermDockerControl]; !reflect.DeepEqual(got, []string{"web-*"}) || en.TypedID != "x" {
		t.Fatalf("enable = %+v", en)
	}
}

func TestSplitByMinTrinetra(t *testing.T) {
	nodes := []fleet.Node{{ID: "a", Version: "0.7.0"}, {ID: "b", Version: "0.6.9"}, {ID: "c"}, {ID: "d", Version: "garbage"}, {ID: "e", Version: "dev"}, {ID: "f", Version: "0.8.0-beta.1"}}
	ok, old := splitByMinTrinetra(nodes, "0.7.0")
	ids := func(ns []fleet.Node) string {
		var s string
		for _, n := range ns {
			s += n.ID
		}
		return s
	}
	if ids(ok) != "aef" || ids(old) != "bcd" {
		t.Fatalf("ok %s old %s", ids(ok), ids(old))
	}
	if ok, old := splitByMinTrinetra(nodes, ""); len(ok) != len(nodes) || old != nil {
		t.Fatal("no min must keep every node")
	}
}

func TestPushWithNoQualifyingNodeRegistersNothing(t *testing.T) {
	fx := newPusherFixture(t, plugin.TrustVerified)
	controlPlugin(fx, func(m *manifest.Manifest) { m.MinTrinetra = "0.7.0" })
	fx.nodes = []fleet.Node{{ID: "n1", Name: "web-1", Version: "0.6.0"}, {ID: "n2", Name: "web-2"}}
	_, err := fx.p.Push(plugin.PushRequest{ID: "xp", Nodes: []string{"web-1", "web-2"}, Actor: "root", Via: "web"})
	if err == nil || !strings.Contains(err.Error(), "needs Trinetra 0.7.0 or newer") {
		t.Fatalf("err = %v", err)
	}
	if len(fx.frames) != 0 || len(fx.p.offers) != 0 {
		t.Fatalf("frames %d offers %d", len(fx.frames), len(fx.p.offers))
	}
}
