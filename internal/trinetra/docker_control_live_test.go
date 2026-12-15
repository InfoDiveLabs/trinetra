package trinetra

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type liveCore struct {
	core.API
	names []string
}

func (c liveCore) Monitoring() (core.MonitoringView, error) {
	var m core.MonitoringView
	for _, n := range c.names {
		m.Containers = append(m.Containers, core.MonitoringContainerView{Name: n})
	}
	return m, nil
}

func liveDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestContainerControlLive drives the real broker path against the Docker this container can reach; run it with TRINETRA_LIVE_DOCKER=1 inside a container that has the socket and the docker CLI.
func TestContainerControlLive(t *testing.T) {
	if os.Getenv("TRINETRA_LIVE_DOCKER") != "1" {
		t.Skip("TRINETRA_LIVE_DOCKER is not 1")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		t.Skip("not in a Docker container")
	}
	own := ownContainer(osFS{}, pathExists)
	if own.Unknown || own.ContainerID == "" {
		t.Fatalf("own container not identified: %+v", own)
	}
	image := os.Getenv("TRINETRA_LIVE_IMAGE")
	if image == "" {
		image = "busybox:latest"
	}
	box, peer, pidPeer := fmt.Sprintf("trinetra-live-%d", os.Getpid()), fmt.Sprintf("trinetra-peer-%d", os.Getpid()), fmt.Sprintf("trinetra-pidpeer-%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", box, peer, pidPeer).Run() })
	boxID := liveDocker(t, "run", "-d", "--name", box, image, "sleep", "600")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", boxID).Run() })
	liveDocker(t, "run", "-d", "--name", boxID, image, "sleep", "600")
	errBox := fmt.Sprintf("trinetra-err-%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", errBox).Run() })
	liveDocker(t, "run", "-d", "--name", errBox, image, "sleep", "600")
	liveDocker(t, "run", "-d", "--name", peer, "--network", "container:"+own.ContainerID, image, "sleep", "600")
	liveDocker(t, "run", "-d", "--name", pidPeer, "--pid", "container:"+own.ContainerID, image, "sleep", "600")
	ownName := strings.TrimPrefix(liveDocker(t, "inspect", "--format", "{{.Name}}", own.ContainerID), "/")

	da := dockerAccess{available: true}
	cs, err := da.list(osExec{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cs {
		names = append(names, c.Name)
	}
	var audit []string
	orig := pluginActionAudit
	pluginActionAudit = func(e plugin.AuditEntry) error { audit = append(audit, e.Detail); return nil }
	t.Cleanup(func() { pluginActionAudit = orig })
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"start", "stop", "restart", "pause", "unpause", "kill"}, Targets: []string{"all"}, Unattended: true}}}
	perms := []manifest.Permission{manifest.PermDockerControl, manifest.PermDockerRead}
	m := manifest.Manifest{ID: "live", Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	stateDir := t.TempDir()
	j := errlog.Open(errlog.Options{Dir: errlog.Dir(stateDir)})
	t.Cleanup(j.Close)
	oldJ := daemonJournal
	daemonJournal = j
	t.Cleanup(func() { daemonJournal = oldJ })
	d := &pluginDeps{stateDir: stateDir, self: liveCore{names: names}, docker: da,
		inventory: newHostTestInventory(plugin.Installed{ID: "live", Version: "1.0.0", State: plugin.StateEnabled, Granted: perms, GrantedScope: scope, Manifest: m})}
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.Registrar.Register("live", perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Host.Hello("live", protocol.HelloRequest{HostAPI: "^1.3", PluginID: "live", PluginVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	act := func(verb, name string, timeoutS int) error {
		resp, err := svc.Host.ContainerAction("live", protocol.ContainerActionRequest{Name: name, Verb: verb, TimeoutS: timeoutS})
		if err != nil || resp.Job == "" {
			return err
		}
		for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			st, err := svc.Jobs.Status("live", resp.Job)
			if err != nil {
				return err
			}
			if st.State != protocol.JobRunning {
				if st.State != protocol.JobOK {
					return fmt.Errorf("job %s: %s", st.State, st.Output)
				}
				time.Sleep(50 * time.Millisecond)
				return nil
			}
		}
		return fmt.Errorf("job %s did not end", resp.Job)
	}
	state := func() string { return liveDocker(t, "inspect", "--format", "{{.State.Status}}", box) }
	started := func() string { return liveDocker(t, "inspect", "--format", "{{.State.StartedAt}}", box) }

	if err := act("stop", box, 1); err != nil || state() != "exited" {
		t.Fatalf("stop: %v %s", err, state())
	}
	if err := act("start", box, 0); err != nil || state() != "running" {
		t.Fatalf("start: %v %s", err, state())
	}
	before := started()
	if err := act("restart", box, 1); err != nil || state() != "running" || started() == before {
		t.Fatalf("restart: %v %s", err, state())
	}
	if err := act("pause", box, 0); err != nil || state() != "paused" {
		t.Fatalf("pause: %v %s", err, state())
	}
	if err := act("unpause", box, 0); err != nil || state() != "running" {
		t.Fatalf("unpause: %v %s", err, state())
	}
	if err := act("kill", box, 0); err != nil || state() != "exited" {
		t.Fatalf("kill: %v %s", err, state())
	}
	if err := act("start", ownName, 0); err == nil || !strings.Contains(err.Error(), "Trinetra's own container") {
		t.Fatalf("own container: %v", err)
	}
	if err := act("stop", peer, 0); err == nil || !strings.Contains(err.Error(), "shares Trinetra's network") {
		t.Fatalf("network peer: %v", err)
	}
	if err := act("start", own.ContainerID[:12], 0); err == nil || !strings.Contains(err.Error(), "is not a container this plugin may control") {
		t.Fatalf("id prefix: %v", err)
	}
	if s := liveDocker(t, "inspect", "--format", "{{.State.Status}}", peer); s != "running" {
		t.Fatalf("peer %s", s)
	}
	if err := act("stop", pidPeer, 0); err == nil || !strings.Contains(err.Error(), "shares Trinetra's process namespace") {
		t.Fatalf("pid peer: %v", err)
	}
	if err := act("unpause", errBox, 0); err == nil {
		t.Fatal("unpause of a running container succeeded")
	}
	j.Flush(5 * time.Second)
	var found bool
	err = errlog.Scan(errlog.Dir(stateDir), func(r errlog.Record) bool {
		found = found || r.Component == "broker:docker.control" && r.Fields["verb"] == "unpause" && r.Fields["argv"] == "docker unpause -- [redacted]"
		return true
	})
	if err != nil || !found {
		t.Fatalf("broker error record: %v", err)
	}
	if err := da.verify(cancelExec{context.Background()}, boxID, box); err != nil {
		t.Fatal(err)
	}
	liveDocker(t, "rm", "-f", box)
	if err := da.verify(cancelExec{context.Background()}, boxID, box); err == nil {
		t.Fatal("verify accepted the decoy named like the removed id")
	}
	t.Logf("audit:\n%s", strings.Join(audit, "\n"))
}
