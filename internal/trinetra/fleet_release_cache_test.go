package trinetra

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/update/updatetest"
)

type recSource struct {
	mu    sync.Mutex
	files map[string][]byte
	asked []string
}

func (s *recSource) ReleaseAsset(_ context.Context, _ string, name string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.asked = append(s.asked, name)
	s.mu.Unlock()
	b, ok := s.files[name]
	if !ok {
		return nil, update.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *recSource) ChannelAsset(context.Context, string) (io.ReadCloser, error) {
	return nil, update.ErrNoChannel
}

func (s *recSource) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]string(nil), s.asked...)
	sort.Strings(out)
	return out
}

func multiArchRelease(t *testing.T, version string, arches ...string) *recSource {
	t.Helper()
	m := update.Manifest{Schema: 1, Product: "trinetra", Version: version, Channel: "stable", Published: "2026-10-01T10:00:00Z", MinUpgradeFrom: "0.4.1"}
	src := &recSource{files: map[string][]byte{}}
	for _, arch := range arches {
		for _, bin := range []string{"trinetra", "trinetra-ctl", "trinetra-web"} {
			name := bin + "-linux-" + arch
			b := []byte("binary " + version + " " + name)
			h := sha256.Sum256(b)
			m.Files = append(m.Files, update.File{Name: name, OS: "linux", Arch: arch, Size: int64(len(b)), SHA256: hex.EncodeToString(h[:])})
			src.files[name] = b
		}
	}
	mb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	src.files["manifest.json"] = mb
	src.files["manifest.ci.sig"] = updatetest.NewTestSigner(1).SignRelease(mb)
	src.files["manifest.maint.sig"] = updatetest.NewTestSigner(2).SignRelease(mb)
	return src
}

func newCache(t *testing.T) (*releaseCache, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "releases")
	c, err := OpenReleaseCache(dir, testKeys())
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func TestReleaseCacheVerifiesAndFetchesOnlyRequestedArches(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64", "arm64")
	m, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"})
	if err != nil || m.Version != "0.7.0" {
		t.Fatalf("%v %+v", err, m)
	}
	for _, n := range src.names() {
		if strings.Contains(n, "arm64") {
			t.Fatalf("fetched an arch nobody asked for: %v", src.names())
		}
	}
	for _, n := range []string{"manifest.json", "manifest.ci.sig", "manifest.maint.sig", "trinetra-linux-amd64", "trinetra-ctl-linux-amd64", "trinetra-web-linux-amd64"} {
		if _, err := os.Stat(filepath.Join(dir, "0.7.0", n)); err != nil {
			t.Fatalf("missing %s: %v", n, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "0.7.0", "trinetra-linux-arm64")); err == nil {
		t.Fatal("arm64 must not be cached")
	}
	if !c.Has("0.7.0", []string{"amd64"}) || c.Has("0.7.0", []string{"amd64", "arm64"}) || c.Has("0.8.0", nil) {
		t.Fatal("Has wrong")
	}
	if !c.Has("v0.7.0", []string{"amd64"}) {
		t.Fatal("version is normalised")
	}
}

func TestReleaseCacheAddsArchToExistingVersion(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64", "arm64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	src.asked = nil
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64", "arm64"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range src.names() {
		if strings.Contains(n, "amd64") && n != "manifest.json" {
			t.Fatalf("refetched a cached file: %v", src.names())
		}
	}
	if !c.Has("0.7.0", []string{"amd64", "arm64"}) {
		t.Fatal("arm64 missing")
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "0.7.0"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("leftover %s", e.Name())
		}
	}
}

func TestReleaseCacheRejectsBadSignatureAndLeavesNothing(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	src.files["manifest.maint.sig"] = updatetest.NewTestSigner(9).SignRelease(src.files["manifest.json"])
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); !errors.Is(err, update.ErrBadSignature) {
		t.Fatalf("err = %v", err)
	}
	assertNoVersionDirs(t, dir)
}

func TestReleaseCacheRejectsTamperedFileAndLeavesNothing(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	src.files["trinetra-web-linux-amd64"] = []byte("evil bytes of the wrong content")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err == nil {
		t.Fatal("tampered file accepted")
	}
	assertNoVersionDirs(t, dir)
}

func assertNoVersionDirs(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		t.Fatalf("leftover in cache: %s", e.Name())
	}
}

func TestReleaseCacheRejectsManifestOfAnotherVersion(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.6.9", "amd64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err == nil {
		t.Fatal("a manifest for another version must be refused")
	}
	assertNoVersionDirs(t, dir)
}

func TestReleaseCacheUnknownArch(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"arm64"}); err == nil {
		t.Fatal("arch not in manifest")
	}
	assertNoVersionDirs(t, dir)
}

func TestReleaseCacheEnsureRepairsCorruptedFile(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "0.7.0", "trinetra-linux-amd64")
	b, _ := os.ReadFile(p)
	b[0] ^= 0xff
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, src.files["trinetra-linux-amd64"]) {
		t.Fatal("corrupted file was not re-fetched")
	}
}

func TestOpenReleaseCacheRemovesLeftoverTmp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "releases")
	os.MkdirAll(filepath.Join(dir, ".tmp-0.7.0-abc"), 0o700)
	os.WriteFile(filepath.Join(dir, ".tmp-0.7.0-abc", "x"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(dir, "0.6.0"), 0o700)
	if _, err := OpenReleaseCache(dir, testKeys()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-0.7.0-abc")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("tmp dir survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "0.6.0")); err != nil {
		t.Fatal("real versions must survive")
	}
}

func TestReleaseCacheOpenOnlyServesManifestFiles(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64", "arm64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "0.7.0", "stray"), []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(dir, "secret"), []byte("secret"), 0o600)

	for _, n := range []string{"manifest.json", "manifest.ci.sig", "manifest.maint.sig", "trinetra-linux-amd64"} {
		rc, mod, err := c.OpenRelease("0.7.0", n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if len(b) == 0 || mod.IsZero() {
			t.Fatalf("%s: empty or no mtime", n)
		}
	}
	bad := []struct{ v, n string }{
		{"0.7.0", "stray"},
		{"0.7.0", "trinetra-linux-arm64"},
		{"0.7.0", "../secret"},
		{"0.7.0", "../../secret"},
		{"0.7.0", ".."},
		{"0.7.0", "."},
		{"0.7.0", ""},
		{"0.7.0", "a/b"},
		{"0.7.0", `..\secret`},
		{"..", "secret"},
		{"../releases", "secret"},
		{"0.7.0-x/../..", "secret"},
		{"0.7", "manifest.json"},
		{"banana", "manifest.json"},
		{"0.8.0", "manifest.json"},
		{"", "manifest.json"},
	}
	for _, b := range bad {
		rc, _, err := c.OpenRelease(b.v, b.n)
		if err == nil {
			rc.Close()
			t.Errorf("OpenRelease(%q, %q) served a file", b.v, b.n)
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("OpenRelease(%q, %q): %v must wrap fs.ErrNotExist", b.v, b.n, err)
		}
	}
}

func TestReleaseCacheOpenRefusesTamperedManifest(t *testing.T) {
	c, dir := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "0.7.0", "manifest.json")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, bytes.Replace(b, []byte("0.4.1"), []byte("0.1.0"), 1), 0o600)
	if rc, _, err := c.OpenRelease("0.7.0", "trinetra-linux-amd64"); err == nil {
		rc.Close()
		t.Fatal("must not serve files of a release whose manifest no longer verifies")
	}
}

func ptrFor(channel, version string, issued, expires time.Time) (p, sig []byte) {
	p, _ = json.Marshal(update.Pointer{Schema: 1, Product: "trinetra", Channel: channel, Version: version,
		Issued: issued.Format(time.RFC3339), Expires: expires.Format(time.RFC3339)})
	return p, updatetest.NewTestSigner(3).SignPointer(p)
}

func TestReleaseCachePointers(t *testing.T) {
	c, _ := newCache(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	p, sig := ptrFor("stable", "0.7.0", now.Add(-time.Hour), now.Add(24*time.Hour))
	got, err := c.StorePointer("stable", p, sig)
	if err != nil || got.Version != "0.7.0" {
		t.Fatalf("%v %+v", err, got)
	}
	for _, n := range []string{"stable.json", "stable.json.sig"} {
		rc, _, err := c.OpenChannel(n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		rc.Close()
	}
	for _, n := range []string{"beta.json", "../stable.json", "stable", "", "x.json"} {
		if rc, _, err := c.OpenChannel(n); err == nil {
			rc.Close()
			t.Errorf("OpenChannel(%q) served", n)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q: %v", n, err)
		}
	}

	badSig := updatetest.NewTestSigner(9).SignPointer(p)
	if _, err := c.StorePointer("stable", p, badSig); !errors.Is(err, update.ErrBadSignature) {
		t.Fatalf("bad pointer signature: %v", err)
	}
	if _, err := c.StorePointer("beta", p, sig); err == nil {
		t.Fatal("pointer for another channel")
	}
	pe, se := ptrFor("beta", "0.8.0-beta.1", now.Add(-48*time.Hour), now.Add(-time.Hour))
	if _, err := c.StorePointer("beta", pe, se); !errors.Is(err, update.ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	if rc, _, err := c.OpenChannel("beta.json"); err == nil {
		rc.Close()
		t.Fatal("rejected pointer must not be stored")
	}
}

func TestReleaseCachePrune(t *testing.T) {
	c, dir := newCache(t)
	for _, v := range []string{"0.5.0", "0.6.0", "0.7.0", "0.8.0", "0.9.0"} {
		if _, err := c.EnsureCached(context.Background(), multiArchRelease(t, v, "amd64"), v, []string{"amd64"}); err != nil {
			t.Fatal(err)
		}
	}
	p, sig := ptrFor("stable", "0.9.0", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if _, err := c.StorePointer("stable", p, sig); err != nil {
		t.Fatal(err)
	}
	if err := c.Prune(2, "0.5.0"); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	sort.Strings(got)
	want := []string{"0.5.0", "0.8.0", "0.9.0", "channels"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("kept %v, want %v", got, want)
	}
}

func TestReleaseCacheSourceFeedsUpdater(t *testing.T) {
	c, _ := newCache(t)
	src := multiArchRelease(t, "0.7.0", "amd64")
	if _, err := c.EnsureCached(context.Background(), src, "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	ds := c.Source("0.7.0")
	m, _, err := update.FetchRelease(context.Background(), ds, testKeys(), "0.7.0")
	if err != nil || m.Version != "0.7.0" {
		t.Fatalf("%v %+v", err, m)
	}
	dst := t.TempDir()
	for _, f := range m.Files {
		if f.Arch != "amd64" {
			continue
		}
		if _, err := update.FetchVerified(context.Background(), ds, "0.7.0", f, dst, 0o755); err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
	}
}

func TestReleaseCacheSourceOfBadVersionReadsNothing(t *testing.T) {
	c, _ := newCache(t)
	ds := c.Source("../..")
	if rc, err := ds.ReleaseAsset(context.Background(), "x", "manifest.json"); err == nil {
		rc.Close()
		t.Fatal("a bad version must not resolve to a readable directory")
	}
}

func TestLazyReleaseStoreServesTheCacheAndOpensItOnDemand(t *testing.T) {
	c, _ := newCache(t)
	if _, err := c.EnsureCached(context.Background(), multiArchRelease(t, "0.7.0", "amd64"), "0.7.0", []string{"amd64"}); err != nil {
		t.Fatal(err)
	}
	opened := 0
	st := lazyReleaseStore{open: func() (*releaseCache, error) { opened++; return c, nil }}
	rc, _, err := st.OpenRelease("0.7.0", "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if _, _, err := st.OpenRelease("0.8.0", "manifest.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("uncached version: %v", err)
	}
	if opened != 2 {
		t.Fatalf("open called %d times", opened)
	}
	broken := lazyReleaseStore{open: func() (*releaseCache, error) { return nil, errors.New("disk gone") }}
	if _, _, err := broken.OpenChannel("beta.json"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a broken cache must be a server error, not a miss: %v", err)
	}
}
