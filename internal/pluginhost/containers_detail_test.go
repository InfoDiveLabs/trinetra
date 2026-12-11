package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type detailRig struct {
	*hostRig
	runs   int
	ret    []ContainerDetail
	err    error
	now    time.Time
	logged func() []errlogtest.Line
}

func newDetailRig(t *testing.T) *detailRig {
	r := &detailRig{hostRig: newHostRig(t), now: time.Unix(1_800_000_000, 0)}
	r.core.mon = core.MonitoringView{Containers: []core.MonitoringContainerView{
		{Name: "web", State: "running", CPUPct: 2, MemMiB: 10},
		{Name: "db", State: "exited"},
	}}
	r.h.d.Now = func() time.Time { return r.now }
	r.h.d.Log, r.logged = errlogtest.New(t)
	r.h.d.ContainerDetails = func(context.Context) ([]ContainerDetail, error) {
		r.runs++
		return r.ret, r.err
	}
	r.ret = []ContainerDetail{{
		ID: strings.Repeat("a", 64), Name: "web", Image: "nginx:1.27", ImageID: "sha256:" + strings.Repeat("b", 64),
		Health: "healthy", Restarts: 3, StartedAt: 1_700_000_000,
		Labels: map[string]string{"com.docker.compose.project": "shop", "SECRET": "hunter2"},
	}}
	r.enable(t, "a", manifest.PermDockerRead)
	r.enable(t, "b", manifest.PermDockerRead)
	return r
}

func TestContainersCarryDetails(t *testing.T) {
	r := newDetailRig(t)
	cs, err := r.h.Containers("a")
	if err != nil || len(cs) != 2 {
		t.Fatalf("%+v %v", cs, err)
	}
	w := cs[0]
	if w.Name != "web" || w.State != "running" || w.CPUPct != 2 || w.ID != strings.Repeat("a", 64) || w.Image != "nginx:1.27" ||
		w.ImageID != "sha256:"+strings.Repeat("b", 64) || w.Health != "healthy" || w.Restarts != 3 || w.StartedAt != 1_700_000_000 || w.ComposeProject != "shop" {
		t.Fatalf("%+v", w)
	}
	if d := cs[1]; d.Name != "db" || d.Image != "" || d.Labels != nil {
		t.Fatalf("%+v", d)
	}
}

func TestLabelsAreAllowListed(t *testing.T) {
	r := newDetailRig(t)
	r.ret[0].Labels = map[string]string{
		"com.docker.compose.service": "web", "trinetra.control": "true", "org.opencontainers.image.source": "https://x",
		"traefik.http.routers.x.rule": "Host(`x`)", "SECRET": "s", "com.example.token": "t",
	}
	cs, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	l := cs[0].Labels
	if len(l) != 3 || l["com.docker.compose.service"] != "web" || l["trinetra.control"] != "true" || l["org.opencontainers.image.source"] != "https://x" {
		t.Fatalf("%v", l)
	}
}

func TestLabelCaps(t *testing.T) {
	r := newDetailRig(t)
	r.ret[0].Labels = map[string]string{"trinetra.big": strings.Repeat("v", 1024)}
	for i := range 39 {
		r.ret[0].Labels[fmt.Sprintf("trinetra.k%02d", i)] = "x"
	}
	cs, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cs[0].Labels); n != 32 {
		t.Fatalf("%d labels", n)
	}
	if _, ok := cs[0].Labels["trinetra.k30"]; !ok {
		t.Fatalf("sorted-first key dropped: %v", cs[0].Labels)
	}
	if _, ok := cs[0].Labels["trinetra.k31"]; ok {
		t.Fatalf("kept past the first 32 sorted keys: %v", cs[0].Labels)
	}
	r.ret[0].Labels = map[string]string{"trinetra.big": strings.Repeat("v", 1024), "trinetra.euro": strings.Repeat("€", 100)}
	r.now = r.now.Add(11 * time.Second)
	cs, _ = r.h.Containers("a")
	if n := len(cs[0].Labels["trinetra.big"]); n != 256 {
		t.Fatalf("value %d bytes", n)
	}
	if e := cs[0].Labels["trinetra.euro"]; len(e) != 255 || !utf8.ValidString(e) {
		t.Fatalf("euro cut to %d bytes, valid %v", len(e), utf8.ValidString(e))
	}
}

func TestLabelKeyLengthAndControlChars(t *testing.T) {
	r := newDetailRig(t)
	long := "trinetra." + strings.Repeat("k", 119)
	r.ret[0].Labels = map[string]string{
		long: "ok", long + "x": "too long",
		"trinetra.c0\x01": "v", "trinetra.tab": "a\tb", "trinetra.del": "a\x7fb", "trinetra.c1": "a\u0085b", "trinetra.nl": "a\nb",
		"trinetra.fine": "café",
	}
	cs, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	l := cs[0].Labels
	if len(l) != 2 || l[long] != "ok" || l["trinetra.fine"] != "café" {
		t.Fatalf("%q", l)
	}
}

func TestDetailsExpiryCountsFromReturn(t *testing.T) {
	r := newDetailRig(t)
	r.h.d.ContainerDetails = func(context.Context) ([]ContainerDetail, error) {
		r.runs++
		r.now = r.now.Add(10 * time.Second)
		return r.ret, nil
	}
	r.h.Containers("a")
	r.h.Containers("a")
	if r.runs != 1 {
		t.Fatalf("runs %d", r.runs)
	}
}

func TestDetailsCachedTenSeconds(t *testing.T) {
	r := newDetailRig(t)
	r.h.Containers("a")
	r.now = r.now.Add(9 * time.Second)
	r.h.Containers("a")
	if r.runs != 1 {
		t.Fatalf("runs %d", r.runs)
	}
	r.now = r.now.Add(2 * time.Second)
	r.h.Containers("a")
	if r.runs != 2 {
		t.Fatalf("runs %d", r.runs)
	}
}

func TestDetailsFailureDegrades(t *testing.T) {
	r := newDetailRig(t)
	r.ret, r.err = nil, errors.New("docker: boom")
	cs, err := r.h.Containers("a")
	if err != nil || len(cs) != 2 || cs[0].Name != "web" || cs[0].State != "running" || cs[0].CPUPct != 2 || cs[0].MemMiB != 10 || cs[0].Image != "" {
		t.Fatalf("%+v %v", cs, err)
	}
	r.now = r.now.Add(30 * time.Second)
	r.h.Containers("a")
	if l := r.logged(); len(l) != 1 || l[0].Level != "WARN" || !strings.Contains(l[0].Msg, "boom") {
		t.Fatalf("logged %+v", l)
	}
	r.now = r.now.Add(31 * time.Second)
	r.h.Containers("a")
	if l := r.logged(); len(l) != 2 {
		t.Fatalf("logged %+v", l)
	}
}

func TestDetailsCacheIsCallerIndependent(t *testing.T) {
	r := newDetailRig(t)
	a, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a[0].Labels["SECRET"]; ok {
		t.Fatal("SECRET reached a")
	}
	a[0].Labels["com.docker.compose.project"] = "changed"
	a[0].Labels["SECRET"] = "planted"
	b, err := r.h.Containers("b")
	if err != nil {
		t.Fatal(err)
	}
	if r.runs != 1 {
		t.Fatalf("runs %d", r.runs)
	}
	if _, ok := b[0].Labels["SECRET"]; ok || b[0].Labels["com.docker.compose.project"] != "shop" || b[0].ComposeProject != "shop" {
		t.Fatalf("b got %v", b[0].Labels)
	}
	if r.ret[0].Labels["com.docker.compose.project"] != "shop" {
		t.Fatal("cached entry changed")
	}
}
