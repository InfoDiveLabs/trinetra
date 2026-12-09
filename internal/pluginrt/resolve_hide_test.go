package pluginrt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func commEnv(t *testing.T) (*env, *pluginhost.Host) {
	t.Helper()
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	e.mustEnable("slo")
	reg := pluginhost.NewRegistrar(control.NewTokens())
	h := pluginhost.NewHost(pluginhost.HostDeps{Inventory: e.m.Inventory, Registrar: reg, Caps: e.m,
		Serve: func(context.Context, string, protocol.ServeRequest) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		}})
	rec, _ := e.store.Load("slo")
	if _, err := reg.Register("slo", rec.Granted, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Hello("slo", protocol.HelloRequest{HostAPI: rec.Manifest.HostAPI, PluginVersion: rec.Manifest.Version, PluginID: "slo"}); err != nil {
		t.Fatal(err)
	}
	return e, h
}

func TestResolveHidesCommunityProviderID(t *testing.T) {
	break_ := map[string]func(e *env){
		"disabled": func(e *env) {
			if err := e.m.Disable("comm", "root", "cli"); err != nil {
				t.Fatal(err)
			}
		},
		"not running": func(e *env) {
			e.sup.mu.Lock()
			delete(e.sup.running, "comm")
			e.sup.mu.Unlock()
		},
		"contract unusable": func(e *env) {
			rec, _ := e.store.Load("comm")
			if err := os.Remove(filepath.Join(e.store.VersionDir("comm", rec.Version), "contracts", "checks@1.json")); err != nil {
				t.Fatal(err)
			}
		},
		"contract mismatch": func(e *env) {
			rec, _ := e.store.Load("comm")
			p := filepath.Join(e.store.VersionDir("comm", rec.Version), "contracts", "checks@1.json")
			if err := os.WriteFile(p, []byte(strings.Replace(contractSrc(0), "check.<name>.up", "check.<name>.evil", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, brk := range break_ {
		t.Run(name, func(t *testing.T) {
			e, h := commEnv(t)
			brk(e)
			_, err := e.m.Resolve("slo", "checks@1")
			if !errors.Is(err, protocol.ErrUnavailable) || strings.Contains(err.Error(), "comm") {
				t.Fatalf("resolve: %v", err)
			}
			_, err = h.CallCapability(context.Background(), "slo", protocol.CapCallRequest{Capability: "checks@1", Method: "list", Request: json.RawMessage(`{}`)})
			if !errors.Is(err, protocol.ErrUnavailable) || strings.Contains(err.Error(), "comm") {
				t.Fatalf("call: %v", err)
			}
			_, err = h.CapSeries("slo", protocol.CapSeriesRequest{Capability: "checks@1", Pattern: "check.*.up"})
			if !errors.Is(err, protocol.ErrUnavailable) || strings.Contains(err.Error(), "comm") {
				t.Fatalf("capseries: %v", err)
			}
		})
	}
}
