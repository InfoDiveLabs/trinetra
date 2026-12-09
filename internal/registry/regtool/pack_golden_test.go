package regtool

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

const (
	goldenSignedSHA   = "b560762ea3ca3dab6cb2701cd7192978bbb1fb8279cbf1ba3b83745fdefe9bc0"
	goldenUnsignedSHA = "0d117cfa8fa9cea752648787197306e68c1e3d6cf84f75d1484e7ccf06f43411"
)

func goldenBuild(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := strings.Replace(manifestSrc, `"host_api": "^1.0"`, `"host_api": "^1.2", "provides": ["checks@1"]`, 1)
	writeFile(t, filepath.Join(dir, "plugin.json"), src, 0o644)
	writeFile(t, filepath.Join(dir, "bin/linux-amd64/trinetra-plugin-hello"), "0123456789abcdef", 0o755)
	writeFile(t, filepath.Join(dir, "files/report.txt"), "golden report\n", 0o644)
	writeFile(t, filepath.Join(dir, "contracts/checks@1.json"), helloContract, 0o644)
	writeFile(t, filepath.Join(dir, plugin.ManifestCISigName), "ci-signature-bytes\n", 0o644)
	writeFile(t, filepath.Join(dir, plugin.ManifestMaintSigName), "maint-signature-bytes\n", 0o644)
	if _, err := pack.FillHashes(dir, "plugin.json"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPackGolden(t *testing.T) {
	dir := goldenBuild(t)
	for _, c := range []struct {
		name string
		fn   func(buildDir, goos, goarch, out string) (string, int64, error)
		want string
	}{
		{"signed", Package, goldenSignedSHA},
		{"unsigned", PackageUnsigned, goldenUnsignedSHA},
	} {
		out := filepath.Join(t.TempDir(), c.name+".tgz")
		sum, size, err := c.fn(dir, "linux", "amd64", out)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		if got := hex.EncodeToString(h[:]); got != sum || int64(len(b)) != size {
			t.Fatalf("%s: returned %s/%d, file is %s/%d", c.name, sum, size, got, len(b))
		}
		if sum != c.want {
			t.Errorf("%s: sha256 = %s, want %s (%d bytes)", c.name, sum, c.want, size)
		}
	}
}
