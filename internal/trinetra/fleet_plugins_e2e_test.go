package trinetra

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/plugintest"
)

type fleetPluginRig struct {
	t      *testing.T
	pkg    plugintest.Package
	m      *e2eMaster
	root   string
	mcfg   *config.Config
	master *e2eDaemon
	child  *e2eChild
	offers atomic.Int32
}

func newFleetPluginRig(t *testing.T) *fleetPluginRig {
	t.Helper()
	r := &fleetPluginRig{t: t, pkg: plugintest.Build(t, t.TempDir()), root: plugintest.ShortDir(t), mcfg: config.Default()}
	r.m = newE2EMasterWith(t, nil)
	r.m.pluginPkgs = &masterPlugins
	r.m.onContact = func(id string, _ time.Time, u *fleet.LiveUpdate) {
		if u != nil {
			masterPlugins.onReport(id, u.Plugins)
		}
	}
	r.m.srv.Close()
	r.startMaster()
	r.m.start(t, "")
	return r
}

func (r *fleetPluginRig) newHub() {
	r.m.hub = fleet.NewHub(funcLog(r.t.Logf))
	r.m.hub.OnConnect(func(id string) { masterPlugins.onConnect(id) })
}

func (r *fleetPluginRig) startMaster() {
	r.newHub()
	fp := &fleetProvider{role: config.RoleMaster, master: &masterState{reg: r.m.reg, hub: r.m.hub, sink: &replicaSink{},
		audit: newAuditLog(filepath.Join(r.root, "audit.jsonl"))}}
	r.master = startE2EDaemonFleet(r.t, r.root, r.pkg.Keys, r.mcfg, fp)
}

func (r *fleetPluginRig) installOnMaster() {
	r.t.Helper()
	if _, err := r.master.mgr.Install(plugin.InstallRequest{Ref: r.pkg.Path, Actor: "root", Via: "cli"}); err != nil {
		r.t.Fatalf("master install: %v", err)
	}
}

func (r *fleetPluginRig) joinChild() {
	r.t.Helper()
	ob, err := fleet.OpenOutbox(r.t.TempDir(), 1<<20)
	if err != nil {
		r.t.Fatal(err)
	}
	var ec *e2eChild
	r.child = newE2EChildOpts(r.t, r.m, ob, e2eChildOpts{Name: "web-1", LiveEvery: 50 * time.Millisecond,
		Live: func() (fleet.LiveUpdate, error) {
			return fleet.LiveUpdate{Version: "v-e2e", Plugins: childPluginReports()}, nil
		},
		OnFrame: func(f fleet.Frame) {
			if f.Type == fleet.FramePluginOffer {
				r.offers.Add(1)
			}
			handleChildPluginFrame(ec.sh.FetchPluginChunk, f)
		}})
	ec = r.child
}

func (r *fleetPluginRig) startChildDaemon() *e2eDaemon {
	r.t.Helper()
	cfg := config.Default()
	fp := &fleetProvider{role: config.RoleChild, masterURL: r.m.srv.URL}
	return startE2EDaemonFleet(r.t, plugintest.ShortDir(r.t), r.pkg.Keys, cfg, fp)
}

func (r *fleetPluginRig) push() {
	r.t.Helper()
	res, err := r.master.mgr.Push(plugin.PushRequest{ID: plugintest.ID, Nodes: []string{"web-1"}, Actor: "root", Via: "cli"})
	if err != nil || len(res.Targets) != 1 {
		r.t.Fatalf("push: %+v %v", res, err)
	}
}

func (r *fleetPluginRig) awaitRunningOnChild(cd *e2eDaemon) {
	r.t.Helper()
	e2eWait(r.t, "pushed plugin running on the child", 60*time.Second, func() bool {
		st, err := cd.mgr.Get(plugintest.ID)
		return err == nil && st.State == plugin.StateEnabled && st.Running && st.Health.Connected
	})
	e2eWait(r.t, "pushed plugin publishing on the child", 30*time.Second, func() bool {
		v, ok := cd.sink.metric("plugin.e2e.latency")
		return ok && v == 42
	})
	e2eWait(r.t, "master sees the node enabled", 30*time.Second, func() bool {
		ns, _ := r.master.mgr.NodeStates(plugintest.ID)
		return len(ns) == 1 && ns[0].Phase == phaseEnabled
	})
}

func TestFleetPluginPushDeliversAndRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a plugin binary")
	}
	r := newFleetPluginRig(t)
	r.installOnMaster()
	r.joinChild()
	cd := r.startChildDaemon()
	r.child.runShipper(t)
	e2eWait(t, "child connected", 30*time.Second, func() bool { return r.m.hub.Connected(r.child.id) })
	r.push()
	r.awaitRunningOnChild(cd)
	st, _ := cd.mgr.Get(plugintest.ID)
	if st.Trust != plugin.TrustVerified || st.Restarts != 0 {
		t.Fatalf("child status %+v", st)
	}
}

func TestFleetPluginPushSurvivesMasterRestartBeforeChildConnects(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a plugin binary")
	}
	r := newFleetPluginRig(t)
	r.installOnMaster()
	r.joinChild()
	r.push()
	if n := r.offers.Load(); n != 0 {
		t.Fatalf("offer reached a child that is not connected: %d", n)
	}

	addr := r.m.addr
	r.m.srv.Close()
	r.master.stop()
	r.startMaster()
	r.m.start(t, addr)

	cd := r.startChildDaemon()
	r.child.runShipper(t)
	r.awaitRunningOnChild(cd)
	time.Sleep(500 * time.Millisecond)
	if n := r.offers.Load(); n != 1 {
		t.Fatalf("child received %d offers, want exactly 1", n)
	}
	st, _ := cd.mgr.Get(plugintest.ID)
	if st.Restarts != 0 {
		t.Fatalf("plugin restarted %d times", st.Restarts)
	}
}
