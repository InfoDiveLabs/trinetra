package regtool

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	checksMinor0 = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
	checksMinor1 = `{"capability":"checks@1","minor":1,"title":"Checks","series":[{"pattern":"check.<name>.up"},{"pattern":"check.<name>.latency","since":1}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
	checksBreaking = `{"capability":"checks@1","minor":1,"title":"Checks","series":[{"pattern":"check.<name>.down"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`
)

func catalogTree(t *testing.T) (dir, plugins string) {
	t.Helper()
	dir, plugins = t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "checks@1/0.json"), checksMinor0, 0o644)
	writeFile(t, filepath.Join(dir, "checks@1/1.json"), checksMinor1, 0o644)
	writeFile(t, filepath.Join(dir, "checks@1/meta.json"), `{"default_provider":"uptime"}`, 0o644)
	writeFile(t, filepath.Join(plugins, "uptime/plugin.json"), `{"id":"uptime","provides":["checks@1"]}`, 0o644)
	writeFile(t, filepath.Join(plugins, "heartbeat/plugin.json"), `{"id":"heartbeat","provides":["checks@1"]}`, 0o644)
	writeFile(t, filepath.Join(plugins, "gpu/plugin.json"), `{"id":"gpu"}`, 0o644)
	return dir, plugins
}

func catalogOpts(dir, plugins string) CatalogOptions {
	return CatalogOptions{Dir: dir, PluginsDir: plugins, Serial: 3, IndexSerial: 7, Lifetime: 720 * time.Hour,
		Now: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
}

func TestBuildCatalog(t *testing.T) {
	dir, plugins := catalogTree(t)
	c, raw, err := BuildCatalog(catalogOpts(dir, plugins))
	if err != nil {
		t.Fatal(err)
	}
	if c.Serial != 3 || c.IndexSerial != 7 || len(c.Capabilities) != 1 {
		t.Fatalf("%+v", c)
	}
	e := c.Capabilities[0]
	if e.Capability != "checks@1" || e.DefaultProvider != "uptime" || strings.Join(e.Providers, ",") != "heartbeat,uptime" || len(e.Minors) != 2 {
		t.Fatalf("%+v", e)
	}
	if e.Minors[1].SHA256 != e.Minors[1].Contract.Hash() {
		t.Fatal("hash not derived from the contract")
	}

	kp := filepath.Join(t.TempDir(), "k")
	pub, err := Keygen(kp)
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := LoadKey(kp)
	sig := SignBytes(priv, "capabilities", raw)
	if sig == nil {
		t.Fatal("no capabilities signing kind")
	}
	now := catalogOpts(dir, plugins).Now
	if _, _, err := registry.VerifyCapCatalog(update.KeySet{Pointer: []ed25519.PublicKey{pub}}, raw, sig, now, registry.CapState{}, 7); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.VerifyIndex(update.KeySet{Pointer: []ed25519.PublicKey{pub}}, raw, sig, now, registry.State{}); !errors.Is(err, protocol.ErrBadSignature) {
		t.Fatalf("catalog signature valid as index: %v", err)
	}

	in := filepath.Join(t.TempDir(), "capabilities.json")
	if err := os.WriteFile(in, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sigPath := in + ".sig"
	if err := SignFile(kp, "capabilities", in, sigPath); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFile(pub, "capabilities", in, sigPath); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFile(pub, "index", in, sigPath); !errors.Is(err, protocol.ErrBadSignature) {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildCatalogRefusesBreakingMinor(t *testing.T) {
	dir, plugins := catalogTree(t)
	writeFile(t, filepath.Join(dir, "checks@1/1.json"), checksBreaking, 0o644)
	if _, _, err := BuildCatalog(catalogOpts(dir, plugins)); err == nil || !strings.Contains(err.Error(), "checks@1") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildCatalogRefusesUnknownDefaultProvider(t *testing.T) {
	for _, def := range []string{"ghost", "gpu"} {
		dir, plugins := catalogTree(t)
		writeFile(t, filepath.Join(dir, "checks@1/meta.json"), `{"default_provider":"`+def+`"}`, 0o644)
		if _, _, err := BuildCatalog(catalogOpts(dir, plugins)); err == nil {
			t.Fatalf("default provider %q accepted", def)
		}
	}
}

func TestBuildCatalogRefusesBadLayout(t *testing.T) {
	cases := map[string]func(dir string){
		"minor file mismatch": func(dir string) { writeFile(t, filepath.Join(dir, "checks@1/2.json"), checksMinor1, 0o644) },
		"wrong capability": func(dir string) {
			writeFile(t, filepath.Join(dir, "checks@1/0.json"), strings.Replace(checksMinor0, "checks@1", "other@1", 1), 0o644)
		},
		"unknown meta field": func(dir string) {
			writeFile(t, filepath.Join(dir, "checks@1/meta.json"), `{"default_provider":"uptime","x":1}`, 0o644)
		},
		"stray file":   func(dir string) { writeFile(t, filepath.Join(dir, "checks@1/notes.txt"), "x", 0o644) },
		"bad dir name": func(dir string) { writeFile(t, filepath.Join(dir, "checks/0.json"), checksMinor0, 0o644) },
		"no minors": func(dir string) {
			_ = os.Remove(filepath.Join(dir, "checks@1/0.json"))
			_ = os.Remove(filepath.Join(dir, "checks@1/1.json"))
		},
	}
	for name, mut := range cases {
		dir, plugins := catalogTree(t)
		mut(dir)
		if _, _, err := BuildCatalog(catalogOpts(dir, plugins)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestBuildCatalogLifetimeAndSerial(t *testing.T) {
	dir, plugins := catalogTree(t)
	o := catalogOpts(dir, plugins)
	o.Lifetime = 60 * 24 * time.Hour
	if _, _, err := BuildCatalog(o); err == nil {
		t.Fatal("over-long lifetime accepted")
	}
	o = catalogOpts(dir, plugins)
	o.Serial = 0
	if _, _, err := BuildCatalog(o); err == nil {
		t.Fatal("zero serial accepted")
	}
}

func TestDirCatalogDefaultProviderIsVerifiedWhenItsSourceIsListed(t *testing.T) {
	dir, plugins := catalogTree(t)
	cat, err := capability.DirCatalog(dir, plugins)
	if err != nil {
		t.Fatal(err)
	}
	if _, verified, ok := cat.DefaultProvider("nope@1"); ok || verified {
		t.Fatalf("unknown capability: %v %v", verified, ok)
	}
}

func TestDirCatalog(t *testing.T) {
	dir, plugins := catalogTree(t)
	cat, err := capability.DirCatalog(dir, plugins)
	if err != nil {
		t.Fatal(err)
	}
	if _, h, ok := cat.Contract("checks@1", 1); !ok || h == "" {
		t.Fatal("contract missing")
	}
	if id, verified, ok := cat.DefaultProvider("checks@1"); !ok || id != "uptime" || !verified {
		t.Fatalf("%q %v %v", id, verified, ok)
	}
	if p := cat.Providers("checks@1"); len(p) != 2 {
		t.Fatalf("%v", p)
	}
}
