package trinetra

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestPruneArgv(t *testing.T) {
	for what, want := range map[string]string{
		"dangling":    "image prune -f",
		"build-cache": "builder prune -f",
		"unused":      "image prune -a -f --filter until=24h",
	} {
		for _, da := range []dockerAccess{{available: true}, {available: true, sudo: true}} {
			var got []string
			x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
				got = append([]string{name}, args...)
				return []byte("Total reclaimed space: 0B\n"), nil
			}}
			var out bytes.Buffer
			if err := da.prune(x, what, &out); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			w := "docker " + want
			if da.sudo {
				w = "sudo -n " + w
			}
			if strings.Join(got, " ") != w {
				t.Errorf("%s: got %q, want %q", what, strings.Join(got, " "), w)
			}
			for _, bad := range []string{"volume", "container", "system", "network"} {
				if strings.Contains(strings.Join(got, " "), bad) {
					t.Errorf("%s: argv %q has %s", what, got, bad)
				}
			}
			if out.String() != "Total reclaimed space: 0B\n" {
				t.Errorf("%s: out %q", what, out.String())
			}
		}
	}
}

func TestPruneArgsCoverExactlyTheVerbs(t *testing.T) {
	keys := slices.Sorted(maps.Keys(pruneArgs))
	want := slices.Sorted(slices.Values(manifest.InfoOf(manifest.PermDockerPrune).Verbs))
	if !slices.Equal(keys, want) {
		t.Fatalf("pruneArgs %v, verbs %v", keys, want)
	}
}

func TestPruneRefusesOtherWhat(t *testing.T) {
	runs := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { runs++; return nil, nil }}
	for _, what := range []string{"volumes", "system", "containers", "-a", "", "networks", "dangling ", "all"} {
		if err := (dockerAccess{available: true}).prune(x, what, &bytes.Buffer{}); err == nil {
			t.Errorf("%q accepted", what)
		}
	}
	if err := (dockerAccess{}).prune(x, "dangling", &bytes.Buffer{}); err == nil {
		t.Error("ran without docker")
	}
	if runs != 0 {
		t.Fatalf("ran %d", runs)
	}
}

func TestPruneErrors(t *testing.T) {
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return []byte("partial\n"), errors.New("exit status 1: sudo: unable to resolve host box\nsudo: a password is required")
	}}
	var out bytes.Buffer
	err := dockerAccess{available: true, sudo: true}.prune(x, "unused", &out)
	if err == nil || err.Error() != `Trinetra reaches Docker through sudo and the sudoers rule does not allow "docker image prune"; see trinetra doctor` {
		t.Fatalf("%v", err)
	}
	if out.String() != "partial\n" {
		t.Fatalf("%q", out.String())
	}
	err = dockerAccess{available: true, sudo: true}.prune(fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: sudo: a password is required")
	}}, "build-cache", &out)
	if err == nil || !strings.Contains(err.Error(), `does not allow "docker builder prune"`) {
		t.Fatalf("%v", err)
	}
	err = dockerAccess{available: true}.prune(fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: Error response from daemon: a prune operation is already running\nmore")
	}}, "dangling", &out)
	if err == nil || err.Error() != "Error response from daemon: a prune operation is already running" {
		t.Fatalf("%v", err)
	}
}

func TestWireHostPassesPruneSeam(t *testing.T) {
	perms := []manifest.Permission{manifest.PermDockerPrune}
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: {Verbs: []string{"dangling"}, Unattended: true}}}
	orig := pluginActionAudit
	pluginActionAudit = func(plugin.AuditEntry) error { return nil }
	t.Cleanup(func() { pluginActionAudit = orig })
	m := manifest.Manifest{ID: "c", Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	d := &pluginDeps{stateDir: t.TempDir(), self: liveCore{},
		inventory: newHostTestInventory(plugin.Installed{ID: "c", Version: "1.0.0", State: plugin.StateEnabled, Granted: perms, GrantedScope: scope, Manifest: m})}
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.Registrar.Register("c", perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Host.Hello("c", protocol.HelloRequest{HostAPI: "^1.3", PluginID: "c", PluginVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Host.DockerPrune("c", protocol.DockerPruneRequest{What: "dangling"})
	if err != nil {
		t.Fatal(err)
	}
	st := waitLiveJob(t, svc, "c", res.Job)
	if st.State != protocol.JobFailed || !strings.Contains(st.Output, "docker is not available") {
		t.Fatalf("%+v", st)
	}
}

func waitLiveJob(t *testing.T, svc *pluginhost.Service, plugin, id string) protocol.JobStatus {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		st, err := svc.Jobs.Status(plugin, id)
		if err != nil {
			t.Fatal(err)
		}
		if st.State != protocol.JobRunning {
			time.Sleep(50 * time.Millisecond)
			return st
		}
	}
	t.Fatalf("job %s did not end", id)
	return protocol.JobStatus{}
}

// TestDockerPruneLive prunes dangling images through the real broker path; run it with TRINETRA_LIVE_DOCKER=1 where no dangling image but the test's own exists.
func TestDockerPruneLive(t *testing.T) {
	if os.Getenv("TRINETRA_LIVE_DOCKER") != "1" {
		t.Skip("TRINETRA_LIVE_DOCKER is not 1")
	}
	if n := liveDocker(t, "images", "-q", "--filter", "dangling=true"); n != "" {
		t.Skipf("dangling images already exist; refusing to prune them: %s", n)
	}
	image := os.Getenv("TRINETRA_LIVE_IMAGE")
	if image == "" {
		image = "busybox:latest"
	}
	tag := fmt.Sprintf("trinetra-prune-live:%d", os.Getpid())
	box := fmt.Sprintf("trinetra-prune-live-%d", os.Getpid())
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", box).Run()
		_ = exec.Command("docker", "rmi", "-f", tag).Run()
	})
	commit := func(script string) string {
		liveDocker(t, "run", "--name", box, image, "sh", "-c", script)
		liveDocker(t, "commit", box, tag)
		liveDocker(t, "rm", box)
		return liveDocker(t, "images", "-q", "--no-trunc", tag)
	}
	id := commit("head -c 3000000 /dev/urandom > /blob")
	commit("echo other > /other")
	if d := liveDocker(t, "images", "-q", "--no-trunc", "--filter", "dangling=true"); d != id {
		t.Fatalf("dangling %q, want only %q", d, id)
	}

	var audit []string
	orig := pluginActionAudit
	pluginActionAudit = func(e plugin.AuditEntry) error { audit = append(audit, e.Detail); return nil }
	t.Cleanup(func() { pluginActionAudit = orig })
	perms := []manifest.Permission{manifest.PermDockerPrune}
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: {Verbs: []string{"dangling"}, Unattended: true}}}
	m := manifest.Manifest{ID: "live", Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	d := &pluginDeps{stateDir: t.TempDir(), self: liveCore{}, docker: dockerAccess{available: true},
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
	if _, err := svc.Host.DockerPrune("live", protocol.DockerPruneRequest{What: "unused"}); err == nil {
		t.Fatal("unused ran without a grant")
	}
	res, err := svc.Host.DockerPrune("live", protocol.DockerPruneRequest{What: "dangling"})
	if err != nil {
		t.Fatal(err)
	}
	st := waitLiveJob(t, svc, "live", res.Job)
	var pr protocol.PruneResult
	if st.State != protocol.JobOK || json.Unmarshal(st.Result, &pr) != nil {
		t.Fatalf("%+v", st)
	}
	if pr.ReclaimedBytes <= 0 || !strings.Contains(st.Output, "Total reclaimed space:") || !strings.Contains(st.Output, strings.TrimPrefix(id, "sha256:")) {
		t.Fatalf("reclaimed %d, output %q", pr.ReclaimedBytes, st.Output)
	}
	if d := liveDocker(t, "images", "-q", "--filter", "dangling=true"); d != "" {
		t.Fatalf("still dangling: %s", d)
	}
	if liveDocker(t, "images", "-q", tag) == "" {
		t.Fatal("the tagged image was removed")
	}
	t.Logf("reclaimed %d\naudit:\n%s\noutput:\n%s", pr.ReclaimedBytes, strings.Join(audit, "\n"), st.Output)
}
