// Fixtures under testdata/own were captured with
//
//	docker run --rm ubuntu:24.04 sh -c 'cat /proc/self/mountinfo; echo ===; cat /proc/self/cgroup'                                          (docker-v2)
//	docker run --rm --privileged -v /var/run/docker.sock:/var/run/docker.sock ubuntu:24.04 sh -c '...'                                      (socket)
//	docker run --rm --cgroupns=host -v /var/lib/docker/containers:/host-containers:ro ubuntu:24.04 sh -c '...'                             (hostns)
//	docker run --rm -v /var/lib/docker/containers:/host-containers:ro -v /var/lib/docker/containers/$P:/peer:ro \
//	  -v /var/lib/docker/containers/$P/hostname:/peer-hostname:ro ubuntu:24.04 sh -c '...'                                                  (extra-mounts)
//
// and edited from those for docker-v1, disagree, cgroup-mismatch, podman, dockerenv, badhex; bare is an Ubuntu 24.04 host.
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

func TestUppercaseOrShortHexIgnored(t *testing.T) {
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
	if got != (pluginhost.Own{}) {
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
