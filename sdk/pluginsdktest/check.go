package pluginsdktest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

// Catalog returns the registry capabilities found above the working directory, and skips the test outside a registry checkout.
func Catalog(t testing.TB) capability.Catalog {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for dir := wd; ; {
		capDir := filepath.Join(dir, "capabilities")
		if fi, err := os.Stat(capDir); err == nil && fi.IsDir() {
			cat, err := capability.DirCatalog(capDir, filepath.Join(dir, "plugins"))
			if err != nil {
				t.Fatal(err)
			}
			return cat
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Skip("not inside a registry checkout: no capabilities/ directory above the plugin")
	return nil
}

// Check runs the static plugin check on the plugin directory above the working directory and fails the test with every finding.
func Check(t testing.TB) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for {
		if fi, err := os.Stat(filepath.Join(dir, "plugin.json")); err == nil && fi.Mode().IsRegular() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no plugin.json in %s or any directory above it", wd)
		}
		dir = parent
	}
	res, err := plugincheck.Dir(dir, plugincheck.Options{
		Static: true, Source: srclint.Source, Imports: srclint.Imports, Outside: srclint.Outside,
	})
	if err != nil {
		t.Fatalf("plugin check: %v", err)
	}
	for _, f := range res.Findings {
		t.Errorf("%s", f)
	}
}
