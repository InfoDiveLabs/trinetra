package control

import (
	"errors"
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestRowHooksOverControlSocket(t *testing.T) {
	mgr := &fakeManager{}
	path, _ := serveForTest(t, providerAPI{&fakeAPI{}, mgr})
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := plugin.RowHooksRequest{Object: "container", Rows: []protocol.RowRef{{Key: "web", State: "running", Name: "web"}}, Role: manifest.RoleAdmin}
	got, err := c.Plugins().RowHooks(req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mgr.calls["RowHooks"], req) {
		t.Fatalf("manager saw %#v", mgr.calls["RowHooks"])
	}
	if a := got.Actions["web"]; len(a) != 1 || a[0].PluginID != "demo" || a[0].ActionID != "stop" || !a[0].Ticketed {
		t.Fatalf("result %+v", got)
	}

	path, _ = serveForTest(t, &fakeAPI{})
	c2, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := c2.Plugins().RowHooks(req); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("without a provider: %v", err)
	}
}
