// Fixtures under testdata/own were captured with
//
//	docker run --rm ubuntu:24.04 sh -c 'cat /proc/self/mountinfo; echo ===; cat /proc/self/cgroup'   (docker-v2)
//	docker run --rm --privileged -v /var/run/docker.sock:/var/run/docker.sock ubuntu:24.04 sh -c '...'   (socket)
//	docker run --rm --cgroupns=host -v /var/lib/docker/containers:/host-containers:ro ubuntu:24.04 sh -c '...'   (hostns)
//	docker run --rm -v /var/lib/docker/containers:/host-containers:ro -v /var/lib/docker/containers/$P:/peer:ro \
//	  -v /var/lib/docker/containers/$P/hostname:/peer-hostname:ro ubuntu:24.04 sh -c '...'   (extra-mounts)
//	docker run -d --network container:$P ubuntu:24.04 sh -c '...'   (netpeer)
//	docker run --rm --privileged --pid=host ubuntu:24.04 nsenter -t 1 -m cat /proc/self/mountinfo   (lxc: OrbStack's LXC machine)
//	docker run -d --pid container:$X ubuntu:24.04 sleep 300, then /proc/self and /proc/1 (pidpeer: pid1-* are $X's)
//
// and edited from those for docker-v1, disagree, cgroup-mismatch, podman, dockerenv, badhex and resolv-only;
// bare is an Ubuntu 24.04 host and containerd-pod a Kubernetes pod on containerd.
package trinetra

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

type ownFixture struct{ dir string }

func (f ownFixture) Read(path string) ([]byte, error) {
	switch path {
	case "/proc/self/mountinfo":
		return os.ReadFile(filepath.Join(f.dir, "mountinfo"))
	case "/proc/self/cgroup":
		return os.ReadFile(filepath.Join(f.dir, "cgroup"))
	case "/proc/1/mountinfo", "/proc/1/cgroup":
		base := filepath.Base(path)
		if b, err := os.ReadFile(filepath.Join(f.dir, "pid1-"+base)); err == nil || !errors.Is(err, os.ErrNotExist) {
			return b, err
		}
		return os.ReadFile(filepath.Join(f.dir, base))
	}
	return nil, os.ErrNotExist
}

func (ownFixture) Glob(string) ([]string, error) { return nil, errors.New("no glob") }

func ownOf(t *testing.T, name string) pluginhost.Own {
	t.Helper()
	dir := filepath.Join("testdata", "own", name)
	b, err := os.ReadFile(filepath.Join(dir, "exists"))
	if err != nil {
		t.Fatal(err)
	}
	present := map[string]bool{}
	for _, l := range strings.Fields(string(b)) {
		present[l] = true
	}
	return ownContainer(ownFixture{dir}, func(p string) bool { return present[p] })
}

func wantOwn(t *testing.T, name string, want pluginhost.Own) {
	t.Helper()
	if got := ownOf(t, name); got != want {
		t.Fatalf("%s: got %+v, want %+v", name, got, want)
	}
}

func TestOwnContainerDockerCgroupV2(t *testing.T) {
	wantOwn(t, "docker-v2", pluginhost.Own{ContainerID: "444f2254d870b008082f7eae74f7b5b779c4f9ff9aea5b8e4e1d5207144c53d9"})
}

func TestOwnContainerDockerCgroupV1(t *testing.T) {
	wantOwn(t, "docker-v1", pluginhost.Own{ContainerID: "8f2c4e6a1b3d5f7092846a1c3e5b7d9f0a2c4e6b8d0f1a3c5e7b9d1f3a5c7e9b"})
}

func TestOwnContainerHostCgroupNamespace(t *testing.T) {
	wantOwn(t, "hostns", pluginhost.Own{ContainerID: "52f590e3c468769475c84b59e5ae6a2ee2334f43f5bdfc6222fe5478af8de23d"})
}

func TestOwnContainerSocketMounted(t *testing.T) {
	wantOwn(t, "socket", pluginhost.Own{ContainerID: "e46a200a48d74d1373c5830276c9b14828ce72dc5ad3d2ada9711e9012e99aec"})
}

func TestOwnContainerIgnoresOtherContainersMounts(t *testing.T) {
	wantOwn(t, "extra-mounts", pluginhost.Own{ContainerID: "269f75ac0f2ee7ab3be1c1ef9a10a80a2a5463d5476d47afe1492d95ee8bc48f"})
}

func TestOwnContainerAnchorsDisagreeIsUnknown(t *testing.T) {
	wantOwn(t, "disagree", pluginhost.Own{Unknown: true})
}

func TestOwnContainerCgroupDisagreesIsUnknown(t *testing.T) {
	wantOwn(t, "cgroup-mismatch", pluginhost.Own{Unknown: true})
}

func TestOwnContainerPodmanIsUnknown(t *testing.T) {
	wantOwn(t, "podman", pluginhost.Own{Unknown: true})
}

func TestOwnContainerDockerenvWithoutID(t *testing.T) {
	wantOwn(t, "dockerenv", pluginhost.Own{Unknown: true})
}

func TestBareHost(t *testing.T) {
	wantOwn(t, "bare", pluginhost.Own{})
}

func TestUppercaseOrShortHexIsUnknown(t *testing.T) {
	wantOwn(t, "badhex", pluginhost.Own{Unknown: true})
	mi, err := os.ReadFile(filepath.Join("testdata", "own", "bare", "mountinfo"))
	if err != nil {
		t.Fatal(err)
	}
	cg, err := os.ReadFile(filepath.Join("testdata", "own", "badhex", "cgroup"))
	if err != nil {
		t.Fatal(err)
	}
	got := ownContainer(fakeFS{files: map[string]string{"/proc/self/mountinfo": string(mi), "/proc/self/cgroup": string(cg)}}, func(string) bool { return false })
	if got != (pluginhost.Own{Unknown: true}) {
		t.Fatalf("cgroup with bad hex: %+v", got)
	}
}

func TestOwnContainerUnreadableIsUnknown(t *testing.T) {
	mi, err := os.ReadFile(filepath.Join("testdata", "own", "bare", "mountinfo"))
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) bool { return false }
	if got := ownContainer(fakeFS{files: map[string]string{"/proc/self/cgroup": "0::/\n"}}, none); got != (pluginhost.Own{Unknown: true}) {
		t.Fatalf("no mountinfo: %+v", got)
	}
	if got := ownContainer(fakeFS{files: map[string]string{"/proc/self/mountinfo": string(mi)}}, none); got != (pluginhost.Own{Unknown: true}) {
		t.Fatalf("no cgroup: %+v", got)
	}
}

func TestOwnContainerLive(t *testing.T) {
	if _, err := os.Stat("/.dockerenv"); err != nil {
		t.Skip("not in a Docker container")
	}
	h, err := os.ReadFile("/etc/hostname")
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimSpace(string(h))
	got := ownContainer(osFS{}, pathExists)
	if got.Unknown || len(host) != 12 || !strings.HasPrefix(got.ContainerID, host) {
		t.Fatalf("hostname %q, got %+v", host, got)
	}
}

func TestOwnContainerNetworkPeerNamesTheAnchor(t *testing.T) {
	wantOwn(t, "netpeer", pluginhost.Own{ContainerID: "28a4c8b5300fc24a6f7946deac46cd1b739fbad07d10f07a859e9cd0f37017fd"})
}

func TestOwnContainerdPodIsUnknown(t *testing.T) {
	wantOwn(t, "containerd-pod", pluginhost.Own{Unknown: true})
}

func TestOwnContainerLXCIsZero(t *testing.T) {
	wantOwn(t, "lxc", pluginhost.Own{})
}

func TestOwnContainerCgroupOnlyNeedsDockerenv(t *testing.T) {
	dir := filepath.Join("testdata", "own", "docker-v1")
	got := ownContainer(ownFixture{dir}, func(string) bool { return false })
	if got != (pluginhost.Own{Unknown: true}) {
		t.Fatalf("cgroup id without anchors or /.dockerenv: %+v", got)
	}
}

func TestOwnContainerDescribe(t *testing.T) {
	for name, want := range map[string]string{
		"docker-v2":   "444f2254d870b008082f7eae74f7b5b779c4f9ff9aea5b8e4e1d5207144c53d9",
		"bare":        "not in a container",
		"lxc":         "not in a container",
		"dockerenv":   "runs in a container it cannot identify",
		"disagree":    "runs in a container it cannot identify",
		"resolv-only": "could not tell whether Trinetra runs in a container",
	} {
		dir := filepath.Join("testdata", "own", name)
		b, err := os.ReadFile(filepath.Join(dir, "exists"))
		if err != nil {
			t.Fatal(err)
		}
		_, msg := detectOwn(ownFixture{dir}, func(p string) bool { return strings.Contains(string(b), p) })
		if !strings.Contains(msg, want) {
			t.Errorf("%s: %q, want %q", name, msg, want)
		}
	}
	if own := ownOf(t, "resolv-only"); own != (pluginhost.Own{Unknown: true}) {
		t.Fatalf("resolv-only: %+v", own)
	}
}

func TestPathExistsOnlyNotExistIsAbsent(t *testing.T) {
	dir := t.TempDir()
	if pathExists(filepath.Join(dir, "missing")) {
		t.Fatal("missing path reported present")
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !pathExists(filepath.Join(dir, "f")) {
		t.Fatal("file reported absent")
	}
	if !pathExists(filepath.Join(dir, "f", "under-a-file")) {
		t.Fatal("ENOTDIR reported absent")
	}
}

func TestOwnContainerPidNamespaceHost(t *testing.T) {
	wantOwn(t, "pidpeer", pluginhost.Own{ContainerID: "153bfdefac441d89eefba2b1f2bcf387cd0772adee69a86ff4d566aff8368df8",
		PIDHosts: [2]string{"66abfc291bb537f947909530dc945903356cdd53f93ce4a5c5be43af876f294b"}})
}

func TestOwnContainerPidHostBehindNetworkPeer(t *testing.T) {
	wantOwn(t, "pidnetpeer", pluginhost.Own{ContainerID: "312b442600c82c075c943b1a60879a0d615a1ae546fd42f3f229b932736f69dc",
		PIDHosts: [2]string{"e13d96698eb1a1a41a2668788f8119ad4d8622b85091768069b151c87b277c61", "027ef0d3cb9a26b062df1fb4cf6ab3f45f1f1a1634d813763adf5cb810760f61"}})
}

type pid1FS struct {
	ownFixture
	mountinfo, cgroup error
	cg                string
}

func (f pid1FS) Read(path string) ([]byte, error) {
	switch path {
	case "/proc/1/mountinfo":
		if f.mountinfo != nil {
			return nil, f.mountinfo
		}
	case "/proc/1/cgroup":
		if f.cgroup != nil {
			return nil, f.cgroup
		}
		if f.cg != "" {
			return []byte(f.cg), nil
		}
	}
	return f.ownFixture.Read(path)
}

func TestOwnContainerPidNamespaceFromCgroup(t *testing.T) {
	dir := ownFixture{filepath.Join("testdata", "own", "pidpeer")}
	dockerenv := func(p string) bool { return p == "/.dockerenv" }
	self := "153bfdefac441d89eefba2b1f2bcf387cd0772adee69a86ff4d566aff8368df8"
	host := "66abfc291bb537f947909530dc945903356cdd53f93ce4a5c5be43af876f294b"
	other := strings.Repeat("f", 64)
	for _, c := range []struct {
		name string
		fs   pid1FS
		want pluginhost.Own
	}{
		{"cgroupfs driver", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission}, pluginhost.Own{ContainerID: self, PIDHosts: [2]string{host}}},
		{"systemd driver", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cg: "0::/../docker-" + host + ".scope\n"}, pluginhost.Own{ContainerID: self, PIDHosts: [2]string{host}}},
		{"same namespace", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cg: "0::/\n"}, pluginhost.Own{ContainerID: self}},
		{"cgroup names the pid owner, mountinfo its network anchor", pid1FS{ownFixture: dir, cg: "0::/../" + other + "\n"}, pluginhost.Own{ContainerID: self, PIDHosts: [2]string{other, host}}},
		{"cgroup unreadable", pid1FS{ownFixture: dir, cgroup: os.ErrPermission}, pluginhost.Own{Unknown: true}},
		{"host pid namespace", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cg: "0::/../../init.scope\n"}, pluginhost.Own{ContainerID: self}},
		{"cgroup v1 own", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cg: "12:pids:/docker/" + self + "\n"}, pluginhost.Own{ContainerID: self}},
		{"two others", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cg: "0::/../" + host + "/" + strings.Repeat("e", 64) + "\n"}, pluginhost.Own{Unknown: true}},
		{"unreadable", pid1FS{ownFixture: dir, mountinfo: os.ErrPermission, cgroup: os.ErrPermission}, pluginhost.Own{Unknown: true}},
	} {
		if got := ownContainer(c.fs, dockerenv); got != c.want {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}
