package trinetra

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestControlArgv(t *testing.T) {
	id := idA
	for _, c := range []struct {
		verb string
		t    int
		want string
	}{
		{"start", 0, "start -- " + id},
		{"stop", 10, "stop -t 10 -- " + id},
		{"restart", 300, "restart -t 300 -- " + id},
		{"pause", 0, "pause -- " + id},
		{"unpause", 0, "unpause -- " + id},
		{"kill", 0, "kill -s KILL -- " + id},
	} {
		for _, da := range []dockerAccess{{available: true}, {available: true, sudo: true}} {
			var got []string
			x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
				got = append([]string{name}, args...)
				return []byte("ok"), nil
			}}
			if _, err := da.control(x, c.verb, c.t, id); err != nil {
				t.Fatalf("%s: %v", c.verb, err)
			}
			want := "docker " + c.want
			if da.sudo {
				want = "sudo -n " + want
			}
			if strings.Join(got, " ") != want {
				t.Errorf("got %q, want %q", strings.Join(got, " "), want)
			}
		}
	}
}

func TestControlRefusesOtherVerbsAndTimeouts(t *testing.T) {
	runs := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { runs++; return nil, nil }}
	da := dockerAccess{available: true}
	for _, c := range []struct {
		verb string
		t    int
	}{{"rm", 0}, {"exec", 0}, {"", 0}, {"kill -s TERM", 0}, {"stop", -1}, {"stop", 301}, {"start", 5}} {
		if _, err := da.control(x, c.verb, c.t, idA); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
	if _, err := (dockerAccess{}).control(x, "start", 0, idA); err == nil {
		t.Error("ran without docker")
	}
	if runs != 0 {
		t.Fatalf("ran %d", runs)
	}
}

func TestControlRejectsNonHexID(t *testing.T) {
	runs := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { runs++; return nil, nil }}
	for _, id := range []string{"", "web", idA[:12], strings.ToUpper(idA), idA + "a", "--help", idA[:63] + "g", "-" + idA[1:]} {
		if _, err := (dockerAccess{available: true}).control(x, "start", 0, id); err == nil {
			t.Errorf("%q accepted", id)
		}
	}
	if runs != 0 {
		t.Fatalf("ran %d", runs)
	}
}

func resolveLine(id, name, label, hostname, hosts, resolv, net string) string {
	return resolveLinePid(id, name, label, hostname, hosts, resolv, net, "")
}

func resolveLinePid(id, name, label, hostname, hosts, resolv, net, pid string) string {
	return id + "\t" + name + "\t" + label + "\t" + hostname + "\t" + hosts + "\t" + resolv + "\t" + net + "\t" + pid + "\n"
}

func TestResolveArgv(t *testing.T) {
	for _, da := range []dockerAccess{{available: true}, {available: true, sudo: true}} {
		var got []string
		x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
			got = append([]string{name}, args...)
			return []byte(resolveLine(idA, "/web-1", `"true"`, "/d/containers/"+idA+"/hostname", "/d/h", "/d/r", "bridge")), nil
		}}
		f, canon, labelled, err := da.resolve(x, "web-1")
		if err != nil {
			t.Fatal(err)
		}
		want := "docker inspect --type container --format " + dockerResolveFormat + " -- web-1"
		if da.sudo {
			want = "sudo -n " + want
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("got %q", strings.Join(got, " "))
		}
		if canon != "web-1" || !labelled || f != (pluginhost.ContainerFacts{ID: idA, HostnamePath: "/d/containers/" + idA + "/hostname", HostsPath: "/d/h", ResolvConfPath: "/d/r", NetworkMode: "bridge"}) {
			t.Fatalf("%+v %q %v", f, canon, labelled)
		}
	}
	for _, a := range []string{".Id", ".Name", `index .Config.Labels "trinetra.control"`, ".HostnamePath", ".HostsPath", ".ResolvConfPath", ".HostConfig.NetworkMode", ".HostConfig.PidMode"} {
		if !strings.Contains(dockerResolveFormat, a) {
			t.Errorf("format lacks %s", a)
		}
	}
	if strings.Contains(dockerResolveFormat, "Env") || strings.Contains(dockerResolveFormat, "{{json .}}") {
		t.Fatal("format asks for the environment")
	}
}

func TestResolveParse(t *testing.T) {
	run := func(out string, err error) (pluginhost.ContainerFacts, string, bool, error) {
		return dockerAccess{available: true}.resolve(fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(out), err }}, "web-1")
	}
	for _, c := range []struct {
		name, out string
		labelled  bool
	}{
		{"unlabelled", resolveLine(idA, "/web-1", `""`, "", "", "", "default"), false},
		{"label True", resolveLine(idA, "/web-1", `"True"`, "", "", "", "default"), false},
		{"label true with space", resolveLine(idA, "/web-1", `"true "`, "", "", "", "default"), false},
		{"label null", resolveLine(idA, "/web-1", "null", "", "", "", "default"), false},
	} {
		f, canon, labelled, err := run(c.out, nil)
		if err != nil || labelled != c.labelled || canon != "web-1" || f.ID != idA || f.NetworkMode != "default" {
			t.Errorf("%s: %+v %q %v %v", c.name, f, canon, labelled, err)
		}
	}
	for _, c := range []struct{ name, out string }{
		{"empty", ""},
		{"two lines", resolveLine(idA, "/web-1", `""`, "", "", "", "default") + resolveLine(idB, "/web-1", `""`, "", "", "", "default")},
		{"tab in label", resolveLine(idA, "/web-1", "\"a\tb\"", "", "", "", "default")},
		{"short", idA + "\t/web-1\n"},
		{"label not json", resolveLine(idA, "/web-1", "true", "", "", "", "default")},
	} {
		if _, _, _, err := run(c.out, nil); err == nil {
			t.Errorf("%s accepted", c.name)
		}
	}
	f, _, _, err := run(resolveLine(idA[:12], "/web-1", `""`, "", "", "", "default"), nil)
	if err != nil || f.ID != idA[:12] {
		t.Fatalf("a short id must reach the protected set as reported: %+v %v", f, err)
	}
	if _, _, _, err := run("", errors.New("exit status 1: Error: No such object: web-1\nmore")); err == nil || err.Error() != "Error: No such object: web-1" {
		t.Fatalf("%v", err)
	}
	if _, _, _, err := (dockerAccess{available: true}).resolve(fakeExec{fn: func(string, ...string) ([]byte, error) { t.Fatal("ran"); return nil, nil }}, "-f"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestSudoRefusalIsExplained(t *testing.T) {
	for _, msg := range []string{"exit status 1: sudo: a password is required", "exit status 1: sudo: unable to resolve host box: Name or service not known\nsudo: a password is required", "exit status 1: Sorry, user trinetra is not allowed to execute '/usr/bin/docker restart' as root on box."} {
		x := fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errors.New(msg) }}
		_, err := dockerAccess{available: true, sudo: true}.control(x, "restart", 10, idA)
		want := `Trinetra reaches Docker through sudo and the sudoers rule does not allow "docker restart"; see trinetra doctor`
		if err == nil || err.Error() != want {
			t.Fatalf("%v", err)
		}
		_, _, _, err = dockerAccess{available: true, sudo: true}.resolve(x, "web-1")
		if err == nil || !strings.Contains(err.Error(), `does not allow "docker inspect"; see trinetra doctor`) {
			t.Fatalf("%v", err)
		}
	}
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: a password is required")
	}}
	if _, err := (dockerAccess{available: true}).control(x, "start", 0, idA); err == nil || strings.Contains(err.Error(), "sudoers") {
		t.Fatalf("plain access blamed sudo: %v", err)
	}
}

func TestControlErrorFirstLineUncut(t *testing.T) {
	long := "exit status 1: Error response from daemon: " + strings.Repeat("x", 2048) + "\nsecond"
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errors.New(long) }}
	_, err := dockerAccess{available: true}.control(x, "start", 0, idA)
	if err == nil || err.Error() != "Error response from daemon: "+strings.Repeat("x", 2048) {
		t.Fatalf("%v", err)
	}
}

func TestCancelExecStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (cancelExec{ctx}).Run("sh", "-c", "sleep 30"); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	out, err := (cancelExec{context.Background()}).Run("sh", "-c", "echo out; echo err >&2; exit 3")
	if string(out) != "out\n" || err == nil || !strings.Contains(err.Error(), "exit status 3: err") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestWireHostPassesContainerSeams(t *testing.T) {
	perms := []manifest.Permission{manifest.PermDockerControl}
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"start"}, Targets: []string{"all"}, Unattended: true}}}
	m := manifest.Manifest{ID: "c", Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	d := &pluginDeps{stateDir: t.TempDir(), self: liveCore{names: []string{"web"}},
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
	_, err := svc.Host.ContainerAction("c", protocol.ContainerActionRequest{Name: "web", Verb: "start"})
	if err == nil || err.Error() != "docker is not available" {
		t.Fatalf("%v", err)
	}
}
