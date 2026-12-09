package pluginhost

import (
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestHelloReturnsGrantedScope(t *testing.T) {
	r := newHostRig(t)
	r.enableNoHello(t, "probe", plugin.PermMetricsRead)
	p, _ := r.inv.Get("probe")
	p.Manifest.PermScopes = map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"kill"}}}
	p.GrantedScope = plugin.Scope{Perms: map[plugin.Permission]plugin.PermScope{plugin.PermDockerControl: {Verbs: []string{"stop"}, Targets: []string{"web"}}}}
	r.inv.add(p)
	resp, err := r.h.Hello("probe", identityReq(t, p.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resp.Scope, p.GrantedScope) {
		t.Fatalf("%+v", resp.Scope)
	}
}
