package trinetra

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var (
	idA = strings.Repeat("a", 64)
	idB = strings.Repeat("b", 64)
)

func detailLine(id, name, health, labels string) string {
	dir := "/var/lib/docker/containers/" + id + "/"
	return id + "\t" + name + "\tnginx:1.27\tsha256:" + idB + "\t" + health + "\t3\t2026-12-01T10:00:00.123456789Z\t" + labels +
		"\t" + dir + "hostname\t" + dir + "hosts\t" + dir + "resolv.conf\tbridge\t"
}

func TestParseDetails(t *testing.T) {
	out := detailLine(idA, "/web", "healthy", `{"com.docker.compose.project":"shop"}`) + "\n" +
		detailLine(idB, "/db", "", "null") + "\n" +
		"garbage line\n" +
		detailLine("nothex", "/x", "", "{}") + "\n" +
		detailLine(idB, "/y", "", "{not json") + "\n"
	ds := parseDockerDetails(out)
	if len(ds) != 2 {
		t.Fatalf("%+v", ds)
	}
	w := ds[0]
	if w.ID != idA || w.Name != "web" || w.Image != "nginx:1.27" || w.ImageID != "sha256:"+idB || w.Health != "healthy" ||
		w.Restarts != 3 || w.StartedAt != 1796119200 || w.Labels["com.docker.compose.project"] != "shop" {
		t.Fatalf("%+v", w)
	}
	if d := ds[1]; d.Name != "db" || d.Health != "" || d.Labels != nil {
		t.Fatalf("%+v", d)
	}
	dir := "/var/lib/docker/containers/" + idA + "/"
	if f := w.Facts; f != (pluginhost.ContainerFacts{ID: idA, HostnamePath: dir + "hostname", HostsPath: dir + "hosts", ResolvConfPath: dir + "resolv.conf", NetworkMode: "bridge"}) {
		t.Fatalf("facts %+v", f)
	}
}

func TestDetailFactsNeverReachPlugins(t *testing.T) {
	for _, k := range []string{"HostnamePath", "HostsPath", "ResolvConfPath", "NetworkMode", "PidMode"} {
		if _, ok := reflect.TypeOf(protocol.ContainerView{}).FieldByName(k); ok {
			t.Fatalf("ContainerView carries %s", k)
		}
	}
}

func TestDetailsNeverAskForEnv(t *testing.T) {
	var argv [][]string
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		argv = append(argv, append([]string{name}, args...))
		if len(args) > 2 && args[2] == "ps" {
			return []byte(idA + "\n" + "--format\n" + idB + "\n"), nil
		}
		return []byte(detailLine(idA, "/web", "", "{}") + "\n"), nil
	}}
	ds, err := dockerAccess{available: true, sudo: true}.details(x)
	if err != nil || len(ds) != 1 {
		t.Fatalf("%+v %v", ds, err)
	}
	if len(argv) != 2 {
		t.Fatalf("%q", argv)
	}
	if got := strings.Join(argv[0], " "); got != "sudo -n docker ps -aq --no-trunc" {
		t.Fatalf("ps %q", got)
	}
	want := "sudo -n docker inspect --type container --format " + dockerDetailFormat + " " + idA + " " + idB
	if got := strings.Join(argv[1], " "); got != want {
		t.Fatalf("inspect %q", got)
	}
	for _, a := range argv[1] {
		if strings.Contains(a, "Env") || strings.Contains(a, "Mounts") || strings.Contains(a, "{{json .}}") {
			t.Fatalf("asks for %q", a)
		}
	}
}

func TestDetailsSkipInspectWithoutContainers(t *testing.T) {
	runs := 0
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) { runs++; return nil, nil }}
	ds, err := dockerAccess{available: true}.details(x)
	if err != nil || ds != nil || runs != 1 {
		t.Fatalf("%+v %v runs %d", ds, err, runs)
	}
	if _, err := (dockerAccess{}).details(x); err == nil || runs != 1 {
		t.Fatalf("unavailable docker: %v runs %d", err, runs)
	}
}

func TestCtxExecKeepsStderrOutOfOutput(t *testing.T) {
	x := ctxExec{context.Background()}
	out, err := x.Run("sh", "-c", "echo out; echo noise >&2")
	if err != nil || string(out) != "out\n" {
		t.Fatalf("%q %v", out, err)
	}
	_, err = x.Run("sh", "-c", "echo boom >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("%v", err)
	}
}

func TestDetailFormatToleratesNoHealthcheck(t *testing.T) {
	if strings.Contains(dockerDetailFormat, ".State.Health") || !strings.Contains(dockerDetailFormat, `{{with index .State "Health"}}{{.Status}}{{end}}`) {
		t.Fatalf("Docker 29 inspect fails the whole call on a container without a healthcheck: %s", dockerDetailFormat)
	}
}
