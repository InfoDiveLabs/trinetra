package trinetra

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// TestComposeUpdateLive drives docker.update through the real broker against a throwaway project; run it as root with TRINETRA_LIVE_DOCKER=1 inside a container that has the socket, the docker CLI and the Compose plugin.
func TestComposeUpdateLive(t *testing.T) {
	if os.Getenv("TRINETRA_LIVE_DOCKER") != "1" {
		t.Skip("TRINETRA_LIVE_DOCKER is not 1")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil || os.Geteuid() != 0 {
		t.Skip("not root in a Docker container")
	}
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		t.Skip("docker compose is not installed")
	}
	image := os.Getenv("TRINETRA_LIVE_IMAGE")
	if image == "" {
		image = "busybox:latest"
	}
	name := fmt.Sprintf("trinetra-live-%d", os.Getpid())
	dir, err := os.MkdirTemp("", "compose")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "compose.yaml")
	body := fmt.Sprintf("services:\n  web:\n    image: %s\n    command: [\"sleep\", \"600\"]\n  worker:\n    image: %s\n    command: [\"sleep\", \"600\"]\n", image, image)
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write(file, body, 0o644)
	write(filepath.Join(dir, ".env"), "A=1\n", 0o644)
	t.Cleanup(func() {
		_ = exec.Command("docker", "compose", "-p", name, "-f", file, "down", "-t", "1", "--remove-orphans").Run()
	})
	liveDocker(t, "compose", "-p", name, "-f", file, "up", "-d")

	var audit []string
	orig := pluginActionAudit
	pluginActionAudit = func(e plugin.AuditEntry) error { audit = append(audit, e.Detail); return nil }
	t.Cleanup(func() { pluginActionAudit = orig })
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerUpdate: {Verbs: []string{"update"}, Targets: []string{name}, Unattended: true}}}
	perms := []manifest.Permission{manifest.PermDockerUpdate}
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
	update := func() (protocol.JobStatus, error) {
		res, err := svc.Host.ComposeUpdate("live", protocol.ComposeUpdateRequest{Project: name})
		if err != nil {
			return protocol.JobStatus{}, err
		}
		return waitLiveJob(t, svc, "live", res.Job), nil
	}

	refused := func(want string) bool {
		_, err := update()
		return err != nil && !strings.Contains(err.Error(), "/") && len(audit) > 0 && strings.Contains(audit[len(audit)-1], want)
	}

	before := liveDocker(t, "compose", "-p", name, "-f", file, "ps", "-q")
	st, err := update()
	if err != nil || st.State != protocol.JobOK {
		t.Fatalf("update: %v %+v", err, st)
	}
	t.Logf("update output:\n%s", st.Output)
	if after := liveDocker(t, "compose", "-p", name, "-f", file, "ps", "-q"); len(strings.Fields(after)) != 2 || len(strings.Fields(before)) != 2 {
		t.Fatalf("containers before %q after %q", before, after)
	}

	time.Sleep(50 * time.Millisecond)
	write(file, body, 0o664)
	if !refused(file + " is writable by group or others") {
		t.Fatalf("group-writable compose file: %v", audit)
	}
	write(file, body, 0o644)

	inc := filepath.Join(dir, "extra.yaml")
	write(inc, "services:\n  extra:\n    image: "+image+"\n    command: [\"sleep\", \"600\"]\n", 0o644)
	write(file, "include:\n  - extra.yaml\n"+body, 0o644)
	if st, err := update(); err != nil || st.State != protocol.JobOK {
		t.Fatalf("compliant include: %v %+v", err, st)
	}
	if after := liveDocker(t, "compose", "-p", name, "-f", file, "ps", "-q"); len(strings.Fields(after)) != 3 {
		t.Fatalf("containers after include %q", after)
	}
	write(inc, "services:\n  extra:\n    image: "+image+"\n", 0o664)
	if !refused(inc + " is writable by group or others") {
		t.Fatalf("group-writable include: %v", audit)
	}
	write(filepath.Join(dir, "app.env"), "B=2\n", 0o664)
	write(file, strings.Replace(body, "  worker:", "    env_file: app.env\n  worker:", 1), 0o644)
	if !refused(filepath.Join(dir, "app.env") + " is writable by group or others") {
		t.Fatalf("group-writable env_file: %v", audit)
	}
	write(file, body, 0o644)
	write(filepath.Join(dir, ".env"), "A=1\n", 0o646)
	if !refused(filepath.Join(dir, ".env") + " is writable by group or others") {
		t.Fatalf("writable .env: %v", audit)
	}
	write(filepath.Join(dir, ".env"), "A=1\n", 0o644)
	for rule, extra := range map[string]string{
		"uses seccomp":    "    security_opt:\n      - seccomp=./nope.json\n",
		"uses a YAML tag": "    !!binary ZW52X2ZpbGU=: ./app.env\n",
	} {
		write(file, strings.Replace(body, "  worker:", extra+"  worker:", 1), 0o644)
		if !refused(file + " " + rule) {
			t.Fatalf("%s: %v", rule, audit)
		}
	}
	write(file, strings.Replace(body, "image: "+image, "image: trinetra-missing.invalid/none:1", 1), 0o644)
	if st, err := update(); err != nil || st.State != protocol.JobFailed || !strings.Contains(st.Output, "compose pull failed for project "+name) || strings.Contains(st.Output, "/") ||
		!strings.Contains(audit[len(audit)-1], "failed: docker compose pull exited") {
		t.Fatalf("failed pull: %v %+v %v", err, st, audit)
	}
	write(file, body, 0o644)
	if st, err := update(); err != nil || st.State != protocol.JobOK {
		t.Fatalf("update after restoring: %v %+v", err, st)
	}
	t.Logf("audit:\n%s", strings.Join(audit, "\n"))
}
