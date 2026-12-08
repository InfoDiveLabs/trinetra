//go:build trinetra_testkeys

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func TestSignTestkeysWritesBothSignaturesTheTestKeySetTrusts(t *testing.T) {
	dir := t.TempDir()
	mb := []byte(`{"schema":1,"id":"x"}`)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("sign-testkeys", "-dir", dir); code != 0 {
		t.Fatalf("sign-testkeys: %d %q", code, e)
	}
	keys := update.ProductionKeys()
	for name, trusted := range map[string][]update.PublicKey{plugin.ManifestCISigName: keys.CI, plugin.ManifestMaintSigName: keys.Maint} {
		sig, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := update.VerifySignature(trusted, plugin.ManifestSigPrefix, mb, sig); err != nil {
			t.Errorf("%s does not verify: %v", name, err)
		}
	}
}
