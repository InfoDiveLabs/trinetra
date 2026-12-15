package trinetra

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func releaseSourceFixture(t *testing.T) (*e2eChild, *releaseCache, string, *recSource) {
	t.Helper()
	cache, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	if _, err := cache.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	m := newE2EMasterWith(t, cache)
	ob, err := fleet.OpenOutbox(t.TempDir(), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	c := newE2EChild(t, m, ob)
	return c, cache, dir, src
}

func TestFleetReleaseSourceFetchesAndVerifiesEndToEnd(t *testing.T) {
	c, _, _, src := releaseSourceFixture(t)
	fs := fleetReleaseSource{c: c.sh}
	ctx := context.Background()
	m, _, err := update.FetchRelease(ctx, fs, testKeys(), "0.7.0")
	if err != nil || m.Version != "0.7.0" {
		t.Fatalf("FetchRelease: %v", err)
	}
	dst := t.TempDir()
	for _, f := range m.Files {
		p, err := update.FetchVerified(ctx, fs, "0.7.0", f, dst, 0o755)
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		got, _ := os.ReadFile(p)
		if string(got) != string(src.files[f.Name]) {
			t.Fatalf("%s content differs", f.Name)
		}
	}
}

func TestFleetReleaseSourceTamperedByteFailsVerification(t *testing.T) {
	c, _, dir, _ := releaseSourceFixture(t)
	p := filepath.Join(dir, "0.7.0", "trinetra-linux-amd64")
	b, _ := os.ReadFile(p)
	b[3] ^= 0x01
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	fs := fleetReleaseSource{c: c.sh}
	m, _, err := update.FetchRelease(context.Background(), fs, testKeys(), "0.7.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Files {
		if f.Name != "trinetra-linux-amd64" {
			continue
		}
		if _, err := update.FetchVerified(context.Background(), fs, "0.7.0", f, t.TempDir(), 0o755); err == nil {
			t.Fatal("a tampered binary must not verify")
		}
	}
}

func TestFleetReleaseSourceTamperedManifestFailsSignature(t *testing.T) {
	c, _, dir, _ := releaseSourceFixture(t)
	p := filepath.Join(dir, "0.7.0", "manifest.ci.sig")
	os.WriteFile(p, []byte("AAAA\n"), 0o600)
	fs := fleetReleaseSource{c: c.sh}
	if _, _, err := update.FetchRelease(context.Background(), fs, testKeys(), "0.7.0"); err == nil {
		t.Fatal("the child must verify the manifest itself; the master's word is not enough")
	}
}

func TestFleetReleaseSourceMissingMapsToNotFound(t *testing.T) {
	c, _, _, _ := releaseSourceFixture(t)
	fs := fleetReleaseSource{c: c.sh}
	if _, err := fs.ReleaseAsset(context.Background(), "9.9.9", "manifest.json"); !errors.Is(err, update.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := fs.ChannelAsset(context.Background(), "stable.json"); !errors.Is(err, update.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := update.FetchRelease(context.Background(), fs, testKeys(), "9.9.9"); err == nil {
		t.Fatal("unknown release")
	}
	if _, err := update.FetchLatest(context.Background(), fs, testKeys(), "stable", time.Now()); !errors.Is(err, update.ErrNoPointer) {
		t.Fatalf("a missing relayed pointer reads as ErrNoPointer: %v", err)
	}
}

func TestFleetReleaseSourceRefusesBadNames(t *testing.T) {
	c, _, _, _ := releaseSourceFixture(t)
	fs := fleetReleaseSource{c: c.sh}
	for _, n := range []string{"../x", "a/b", "", ".."} {
		if rc, err := fs.ReleaseAsset(context.Background(), "0.7.0", n); err == nil {
			rc.Close()
			t.Errorf("name %q accepted", n)
		}
	}
}
