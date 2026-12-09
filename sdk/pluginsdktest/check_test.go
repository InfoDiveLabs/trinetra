package pluginsdktest_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
)

func TestCatalogSkipsOutsideRegistry(t *testing.T) {
	t.Chdir(t.TempDir())
	r := t.Run("inner", func(t *testing.T) {
		pluginsdktest.Catalog(t)
		t.Error("Catalog returned instead of skipping")
	})
	if !r {
		t.Fatal("inner subtest failed")
	}
}

func TestCatalogFindsRegistry(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/capabilities", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"/plugins/p/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root + "/plugins/p/sub")
	if pluginsdktest.Catalog(t) == nil {
		t.Fatal("nil catalog")
	}
}

func TestFakeHostValidateConfig(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	var m manifest.Manifest
	if err := json.Unmarshal(pluginsdktest.ManifestJSON("probe"), &m); err != nil {
		t.Fatal(err)
	}
	m.ConfigSchema = &manifest.ConfigSchema{Type: "object", Properties: map[string]*manifest.SchemaProp{
		"port": {Type: "integer", Default: json.RawMessage("0")},
		"name": {Type: "string", Default: json.RawMessage(`"x"`)},
	}}
	h.SetManifest(m)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	var seenName string
	p.HandleValidateConfig(func(c pluginsdk.Config) manifest.FieldErrors {
		seenName = c.String("name")
		if c.Int("port") == 0 {
			return manifest.FieldErrors{"port": "must not be 0"}
		}
		return nil
	})
	h.Start(p)
	res, err := h.ValidateConfig(map[string]any{"port": 0})
	if err != nil || res.Errors["port"] != "must not be 0" {
		t.Fatalf("%+v %v", res, err)
	}
	if seenName != "x" {
		t.Fatalf("default not applied: %q", seenName)
	}
	res, err = h.ValidateConfig(map[string]any{"port": 80})
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}
