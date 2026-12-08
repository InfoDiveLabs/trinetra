package web

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

type managerAPI struct {
	core.API
	mgr plugin.Manager
}

func (a managerAPI) Plugins() plugin.Manager { return a.mgr }

func controlBackedEnv(t *testing.T, m *fakeManager) *pluginEnv {
	t.Helper()
	dir, err := os.MkdirTemp("", "sw-pc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() { _ = control.Serve(managerAPI{mgr: m}, ln, "tok") }()
	c, err := control.Dial(filepath.Join(dir, "c.sock"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	e := newPluginEnv(t, nil)
	e.d.Plugins = c.Plugins
	e.h = newHandler(e.d)
	e.m = m
	return e
}

func TestRemoveGuardSurvivesControlSocket(t *testing.T) {
	m := newFakeManager(capProvider("uptime", "Uptime", plugin.TrustVerified, "digest"))
	m.removeErr = fmt.Errorf("%w: uptime provides checks@1 to: digest; uninstall them first or use --force", plugin.ErrRemoveGuard)
	e := controlBackedEnv(t, m)
	rr := e.post(RoleAdmin, "/integrations/uptime/remove", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("code %d: %s", rr.Code, rr.Body.String())
	}
	mustContain(t, rr.Body.String(), "uptime provides checks@1 to: digest", `name="force" value="1"`)
}
