package pluginhost

import (
	"fmt"
	"testing"
)

func TestComposePathLabelsHiddenFromPlugins(t *testing.T) {
	r := newDetailRig(t)
	paths := map[string]string{
		"com.docker.compose.project.config_files":     "/srv/shop/compose.yaml",
		"com.docker.compose.project.working_dir":      "/srv/shop",
		"com.docker.compose.project.environment_file": "/srv/shop/.env",
		"com.docker.compose.project.future_path":      "/srv/shop/x",
	}
	r.ret[0].Labels = map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}
	for k, v := range paths {
		r.ret[0].Labels[k] = v
	}
	cs, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	for k := range paths {
		if _, ok := cs[0].Labels[k]; ok {
			t.Errorf("plugin sees %s", k)
		}
	}
	if cs[0].ComposeProject != "shop" || cs[0].Labels["com.docker.compose.service"] != "web" {
		t.Errorf("%+v", cs[0])
	}
	cached := r.h.containerDetails()[0].Labels
	delete(paths, "com.docker.compose.project.future_path")
	for k, v := range paths {
		if cached[k] != v {
			t.Errorf("cache lost %s: %q", k, cached[k])
		}
	}
	if !r.h.composeListed("shop") {
		t.Error("compose project no longer listed from the cache")
	}
}

func TestControlLabelSurvivesTheCap(t *testing.T) {
	r := newDetailRig(t)
	r.ret[0].Labels = map[string]string{"trinetra.control": "true"}
	for i := range 40 {
		r.ret[0].Labels[fmt.Sprintf("org.opencontainers.image.k%02d", i)] = "x"
	}
	cs, err := r.h.Containers("a")
	if err != nil {
		t.Fatal(err)
	}
	l := cs[0].Labels
	if len(l) != maxLabels || l["trinetra.control"] != "true" {
		t.Fatalf("%d labels, control=%q", len(l), l["trinetra.control"])
	}
	if _, ok := l["org.opencontainers.image.k30"]; !ok {
		t.Errorf("want the first 31 others in sorted order: %v", l)
	}
	if _, ok := l["org.opencontainers.image.k31"]; ok {
		t.Errorf("more than 31 others kept: %v", l)
	}
}
