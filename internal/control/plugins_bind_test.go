package control

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestBindRequiresAdmin(t *testing.T) {
	mgr := &fakeManager{}
	api := providerAPI{&fakeAPI{}, mgr}
	bind := plugin.BindRequest{Consumer: "slo", Capability: "checks@1", Provider: "uptime", Actor: "a", Via: "cli"}

	tk := NewTokens()
	tk.Set("pt", Grant{Name: "p", PluginID: "p", Methods: protocol.AllowedMethods(manifest.Permissions)})
	env, ok := dialAuth(t, api, &fakeHost{}, tk, "pt")
	if !ok {
		t.Fatal("rejected")
	}
	if r := env.call(t, 1, "Plugins.Bind", pluginsParams{Bind: bind}, ""); r.OK || mgr.calls["Bind"] != nil {
		t.Fatalf("a plugin token bound a provider: %+v", r)
	}

	tk.Set("admin", Grant{Name: "cli", Full: true})
	env, ok = dialAuth(t, api, &fakeHost{}, tk, "admin")
	if !ok {
		t.Fatal("rejected")
	}
	if r := env.call(t, 1, "Plugins.Bind", pluginsParams{Bind: bind}, ""); !r.OK {
		t.Fatalf("%+v", r)
	}
	if got, _ := mgr.calls["Bind"].(plugin.BindRequest); got != bind {
		t.Fatalf("manager saw %+v", mgr.calls["Bind"])
	}
}
