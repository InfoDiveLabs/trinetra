package regtool

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

func TestIndexUnchangedByCatalog(t *testing.T) {
	dir := newBuild(t, "1.0.0")
	if _, err := pack.FillHashes(dir, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	pk := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		if _, _, err := PackageUnsigned(dir, "linux", arch, filepath.Join(pk, "hello-1.0.0-linux-"+arch+".tgz")); err != nil {
			t.Fatal(err)
		}
	}
	_, b, err := BuildIndex(IndexOptions{PackagesDir: pk, BaseURL: "https://example.com/dl/{id}-v{version}", Serial: 1,
		Lifetime: 21 * 24 * time.Hour, Now: time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "index.golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(golden, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	pkgFields := regexp.MustCompile(`"(sha256|size)": ("[0-9a-f]{64}"|[0-9]+)`)
	if !bytes.Equal(pkgFields.ReplaceAll(b, nil), pkgFields.ReplaceAll(want, nil)) {
		t.Fatalf("index bytes changed:\n%s", b)
	}
	if _, err := registry.DecodeIndex(want); err != nil {
		t.Fatal(err)
	}
}
