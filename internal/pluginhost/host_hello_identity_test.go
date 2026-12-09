package pluginhost

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func identityReq(t *testing.T, m manifest.Manifest) protocol.HelloRequest {
	t.Helper()
	return protocol.HelloRequest{HostAPI: m.HostAPI, PluginVersion: m.Version, PluginID: m.ID}
}

func TestHelloRefusesIdentityMismatch(t *testing.T) {
	r := newHostRig(t)
	r.enable(t, "probe", manifest.PermMetricsRead)
	p, _ := r.inv.Get("probe")
	good := identityReq(t, p.Manifest)
	cases := []struct {
		name string
		edit func(*protocol.HelloRequest)
		want string
	}{
		{"wrong id", func(q *protocol.HelloRequest) { q.PluginID = "other" }, "plugin_id"},
		{"wrong version", func(q *protocol.HelloRequest) { q.PluginVersion = "9.9.9" }, "plugin_version"},
		{"wrong host_api", func(q *protocol.HelloRequest) { q.HostAPI = "^1.0" }, "host_api"},
		{"old sdk", func(q *protocol.HelloRequest) { q.PluginID = "" }, "rebuild with pluginsdk"},
		{"ok", func(*protocol.HelloRequest) {}, ""},
	}
	for _, c := range cases {
		q := good
		c.edit(&q)
		_, err := r.h.Hello("probe", q)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want containing %q", c.name, err, c.want)
		}
	}
}

func TestHelloDevSessionSkipsIdentity(t *testing.T) {
	r := newHostRig(t)
	_, _ = r.reg.Register("devp", nil, true)
	resp, err := r.h.Hello("devp", protocol.HelloRequest{HostAPI: "1.0"})
	if err != nil || !resp.Dev {
		t.Fatalf("dev: %+v %v", resp, err)
	}
}
