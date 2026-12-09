package pluginsdktest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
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
