package trinetra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

var _ fleet.ReleaseStore = (*releaseCache)(nil)

const maxCachedManifest = 1 << 20

var (
	cacheVersionRe = regexp.MustCompile(`^[0-9A-Za-z.-]+$`)
	channelFiles   = map[string]bool{"stable.json": true, "stable.json.sig": true, "beta.json": true, "beta.json.sig": true}
)

// releaseCache is the master's verified copy of releases it serves to the fleet. A version
// directory has the layout of a release bundle, so update.DirSource reads it. Verification
// here is a convenience: every child verifies again against its own keys.
type releaseCache struct {
	dir  string
	keys update.KeySet
	now  func() time.Time
	mu   sync.Mutex
}

// OpenReleaseCache opens (creating it if needed) the cache at dir and removes interrupted
// downloads.
func OpenReleaseCache(dir string, keys update.KeySet) (*releaseCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	return &releaseCache{dir: dir, keys: keys, now: time.Now}, nil
}

func notServed(format string, a ...any) error {
	return fmt.Errorf("%w: %s", fs.ErrNotExist, fmt.Sprintf(format, a...))
}

func cleanVersion(s string) (string, error) {
	v, err := update.ParseVersion(s)
	if err != nil {
		return "", err
	}
	n := v.String()
	if !cacheVersionRe.MatchString(n) || !update.ValidAssetName(n) {
		return "", fmt.Errorf("update: bad version %q", s)
	}
	return n, nil
}

func (c *releaseCache) versionDir(v string) string { return filepath.Join(c.dir, v) }

func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCachedManifest+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxCachedManifest {
		return nil, fmt.Errorf("%s is too large", filepath.Base(path))
	}
	return b, nil
}

func fetchSmall(ctx context.Context, src update.Source, version, name string) ([]byte, error) {
	rc, err := src.ReleaseAsset(ctx, version, name)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", name, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxCachedManifest+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", name, err)
	}
	if len(b) > maxCachedManifest {
		return nil, fmt.Errorf("%w: %s is too large", update.ErrMalformed, name)
	}
	return b, nil
}

type signedManifest struct {
	m              update.Manifest
	raw, ci, maint []byte
}

func (c *releaseCache) verify(raw, ci, maint []byte, version string) (signedManifest, error) {
	m, err := update.VerifyRelease(c.keys, raw, ci, maint)
	if err != nil {
		return signedManifest{}, err
	}
	if mv, err := cleanVersion(m.Version); err != nil || mv != version {
		return signedManifest{}, fmt.Errorf("%w: manifest is for %s, expected %s", update.ErrMalformed, m.Version, version)
	}
	return signedManifest{m: m, raw: raw, ci: ci, maint: maint}, nil
}

func (c *releaseCache) load(version string) (signedManifest, error) {
	dir := c.versionDir(version)
	if _, err := os.Stat(dir); err != nil {
		return signedManifest{}, notServed("version %s is not cached", version)
	}
	var parts [3][]byte
	for i, n := range []string{"manifest.json", "manifest.ci.sig", "manifest.maint.sig"} {
		b, err := readLimited(filepath.Join(dir, n))
		if err != nil {
			return signedManifest{}, fmt.Errorf("cached release %s: %w", version, err)
		}
		parts[i] = b
	}
	sm, err := c.verify(parts[0], parts[1], parts[2], version)
	if err != nil {
		return signedManifest{}, fmt.Errorf("cached release %s does not verify: %w", version, err)
	}
	return sm, nil
}

func filesForArches(m update.Manifest, arches []string) ([]update.File, error) {
	var out []update.File
	for _, arch := range arches {
		n := 0
		for _, f := range m.Files {
			if f.Arch == arch {
				out = append(out, f)
				n++
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("release %s has no files for %s", m.Version, arch)
		}
	}
	return out, nil
}

func fileValid(path string, f update.File) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
		return false
	}
	h, err := update.HashFile(path)
	return err == nil && h == f.SHA256
}

// EnsureCached verifies release version from src (both signatures) and makes sure every
// file for arches is present with the signed size and hash, re-fetching any that is not.
func (c *releaseCache) EnsureCached(ctx context.Context, src update.Source, version string, arches []string) (update.Manifest, error) {
	v, err := cleanVersion(version)
	if err != nil {
		return update.Manifest{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var parts [3][]byte
	for i, n := range []string{"manifest.json", "manifest.ci.sig", "manifest.maint.sig"} {
		if parts[i], err = fetchSmall(ctx, src, v, n); err != nil {
			return update.Manifest{}, err
		}
	}
	sm, err := c.verify(parts[0], parts[1], parts[2], v)
	if err != nil {
		return update.Manifest{}, err
	}
	files, err := filesForArches(sm.m, arches)
	if err != nil {
		return update.Manifest{}, err
	}
	final := c.versionDir(v)
	if cached, err := readLimited(filepath.Join(final, "manifest.json")); err == nil {
		if !bytes.Equal(cached, sm.raw) {
			return update.Manifest{}, fmt.Errorf("release %s is already cached with a different manifest", v)
		}
		for _, f := range files {
			p := filepath.Join(final, f.Name)
			if fileValid(p, f) {
				continue
			}
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return update.Manifest{}, err
			}
			if _, err := update.FetchVerified(ctx, src, v, f, final, 0o600); err != nil {
				return update.Manifest{}, err
			}
		}
		return sm.m, nil
	}
	if err := os.RemoveAll(final); err != nil {
		return update.Manifest{}, err
	}
	tmp, err := os.MkdirTemp(c.dir, ".tmp-"+v+"-")
	if err != nil {
		return update.Manifest{}, err
	}
	defer os.RemoveAll(tmp)
	for _, f := range files {
		if _, err := update.FetchVerified(ctx, src, v, f, tmp, 0o600); err != nil {
			return update.Manifest{}, err
		}
	}
	for name, b := range map[string][]byte{"manifest.json": sm.raw, "manifest.ci.sig": sm.ci, "manifest.maint.sig": sm.maint} {
		if err := writeFileAtomicSynced(filepath.Join(tmp, name), b, 0o600); err != nil {
			return update.Manifest{}, err
		}
	}
	if err := update.SyncDir(tmp); err != nil {
		return update.Manifest{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return update.Manifest{}, err
	}
	if err := update.SyncDir(c.dir); err != nil {
		return update.Manifest{}, err
	}
	return sm.m, nil
}

// Has reports whether version is cached with every file for arches present at its signed size.
func (c *releaseCache) Has(version string, arches []string) bool {
	v, err := cleanVersion(version)
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	sm, err := c.load(v)
	if err != nil {
		return false
	}
	files, err := filesForArches(sm.m, arches)
	if err != nil {
		return false
	}
	for _, f := range files {
		st, err := os.Lstat(filepath.Join(c.versionDir(v), f.Name))
		if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
			return false
		}
	}
	return true
}

// Manifest returns the verified manifest of a cached version.
func (c *releaseCache) Manifest(version string) (update.Manifest, error) {
	v, err := cleanVersion(version)
	if err != nil {
		return update.Manifest{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	sm, err := c.load(v)
	return sm.m, err
}

// Versions lists cached versions, oldest first.
func (c *releaseCache) Versions() []string {
	ents, err := os.ReadDir(c.dir)
	if err != nil {
		return nil
	}
	type pv struct {
		s string
		v update.Version
	}
	var all []pv
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if n, err := cleanVersion(e.Name()); err == nil && n == e.Name() {
			v, _ := update.ParseVersion(n)
			all = append(all, pv{n, v})
		}
	}
	sort.Slice(all, func(i, j int) bool { return update.CompareVersions(all[i].v, all[j].v) < 0 })
	out := make([]string, len(all))
	for i, p := range all {
		out[i] = p.s
	}
	return out
}

func openRegular(path string) (io.ReadSeekCloser, time.Time, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, time.Time{}, notServed("no such file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, notServed("no such file")
	}
	return f, st.ModTime(), nil
}

// OpenRelease opens a file of a cached release. Only the manifest, its two signatures and
// the files the verified manifest lists are served; every other name wraps fs.ErrNotExist.
func (c *releaseCache) OpenRelease(version, name string) (io.ReadSeekCloser, time.Time, error) {
	v, err := cleanVersion(version)
	if err != nil || !update.ValidAssetName(name) {
		return nil, time.Time{}, notServed("no such release file")
	}
	c.mu.Lock()
	sm, err := c.load(v)
	c.mu.Unlock()
	if err != nil {
		return nil, time.Time{}, err
	}
	allowed := name == "manifest.json" || name == "manifest.ci.sig" || name == "manifest.maint.sig"
	for _, f := range sm.m.Files {
		allowed = allowed || f.Name == name
	}
	if !allowed {
		return nil, time.Time{}, notServed("no such release file")
	}
	return openRegular(filepath.Join(c.versionDir(v), name))
}

// StorePointer verifies a channel pointer and keeps it for relaying to children.
func (c *releaseCache) StorePointer(channel string, pointer, sig []byte) (update.Pointer, error) {
	if channel != "stable" && channel != "beta" {
		return update.Pointer{}, fmt.Errorf("unknown channel %q", channel)
	}
	p, err := update.VerifyPointer(c.keys, pointer, sig, c.now())
	if err != nil {
		return update.Pointer{}, err
	}
	if p.Channel != channel {
		return update.Pointer{}, fmt.Errorf("%w: pointer for %s, wanted %s", update.ErrWrongChannel, p.Channel, channel)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dir := filepath.Join(c.dir, "channels")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return update.Pointer{}, err
	}
	if err := writeFileAtomicSynced(filepath.Join(dir, channel+".json"), pointer, 0o600); err != nil {
		return update.Pointer{}, err
	}
	if err := writeFileAtomicSynced(filepath.Join(dir, channel+".json.sig"), sig, 0o600); err != nil {
		return update.Pointer{}, err
	}
	return p, update.SyncDir(dir)
}

// OpenChannel opens a stored channel pointer or its signature.
func (c *releaseCache) OpenChannel(name string) (io.ReadSeekCloser, time.Time, error) {
	if !channelFiles[name] {
		return nil, time.Time{}, notServed("no such channel file")
	}
	return openRegular(filepath.Join(c.dir, "channels", name))
}

// Prune removes every cached version except inUse and the newest keep others.
func (c *releaseCache) Prune(keep int, inUse string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	protected, _ := cleanVersion(inUse)
	var others []string
	for _, v := range c.Versions() {
		if v != protected {
			others = append(others, v)
		}
	}
	if len(others) <= keep {
		return nil
	}
	for _, v := range others[:len(others)-keep] {
		if err := os.RemoveAll(c.versionDir(v)); err != nil {
			return err
		}
	}
	return update.SyncDir(c.dir)
}

// Source returns a source reading the cached files of one version, for updater.apply.
func (c *releaseCache) Source(version string) update.DirSource {
	v, err := cleanVersion(version)
	if err != nil {
		return update.DirSource{Dir: filepath.Join(c.dir, ".invalid-version")}
	}
	return update.DirSource{Dir: c.versionDir(v)}
}

// lazyReleaseStore serves the master's release cache over the fleet link, opening the cache on first use.
type lazyReleaseStore struct{ open func() (*releaseCache, error) }

var _ fleet.ReleaseStore = lazyReleaseStore{}

func (l lazyReleaseStore) OpenRelease(version, name string) (io.ReadSeekCloser, time.Time, error) {
	c, err := l.open()
	if err != nil {
		return nil, time.Time{}, err
	}
	return c.OpenRelease(version, name)
}

func (l lazyReleaseStore) OpenChannel(name string) (io.ReadSeekCloser, time.Time, error) {
	c, err := l.open()
	if err != nil {
		return nil, time.Time{}, err
	}
	return c.OpenChannel(name)
}
