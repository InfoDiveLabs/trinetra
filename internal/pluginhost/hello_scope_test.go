package pluginhost

import (
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestHelloReturnsGrantedScope(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", manifest.PermMetricsRead)
	p, _ := r.inv.Get("probe")
	p.Manifest.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"kill"}}}
	p.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"stop"}, Targets: []string{"web"}}}}
	r.inv.add(p)
	resp, err := r.h.Hello("probe", identityReq(t, p.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resp.Scope, p.GrantedScope) {
		t.Fatalf("%+v", resp.Scope)
	}
}
