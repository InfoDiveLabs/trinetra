package pack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type packEntry struct {
	name string
	mode int64
	data []byte
}

// ExtraError reports an extra file that is refused or cannot be read.
type ExtraError struct {
	Name string
	Err  error
}

func (e *ExtraError) Error() string { return fmt.Sprintf("pack: extra file %q: %v", e.Name, e.Err) }

func (e *ExtraError) Unwrap() error { return e.Err }

// Write writes a deterministic tar.gz of one platform's plugin package to out, adding the named files of buildDir at the archive root, and returns its sha256 and size.
func Write(buildDir, goos, goarch, out string, extra []string) (string, int64, error) {
	mb, err := os.ReadFile(filepath.Join(buildDir, "plugin.json"))
	if err != nil {
		return "", 0, err
	}
	m, err := manifest.Decode(mb)
	if err != nil {
		return "", 0, err
	}
	var sigs []packEntry
	seen := map[string]bool{}
	for _, name := range extra {
		if name == "" || name == "." || filepath.IsAbs(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
			return "", 0, &ExtraError{name, fmt.Errorf("must name a file directly inside the build directory")}
		}
		if seen[name] {
			return "", 0, &ExtraError{name, fmt.Errorf("listed twice")}
		}
		seen[name] = true
		if name == "plugin.json" || strings.HasPrefix(name, "files/") || strings.HasPrefix(name, "contracts/") {
			return "", 0, &ExtraError{name, fmt.Errorf("collides with an archive entry")}
		}
		st, err := os.Lstat(filepath.Join(buildDir, name))
		if err != nil {
			return "", 0, &ExtraError{name, err}
		}
		if !st.Mode().IsRegular() {
			return "", 0, &ExtraError{name, fmt.Errorf("not a regular file")}
		}
		b, err := os.ReadFile(filepath.Join(buildDir, name))
		if err != nil {
			return "", 0, &ExtraError{name, err}
		}
		sigs = append(sigs, packEntry{name, 0o644, b})
	}
	want, ok := m.BinaryFor(goos, goarch)
	if !ok {
		return "", 0, fmt.Errorf("regtool: manifest has no binary for %s/%s", goos, goarch)
	}
	binRel := manifest.BinaryPath(goos, goarch, m.ID)
	if seen[binRel] {
		return "", 0, &ExtraError{binRel, fmt.Errorf("collides with an archive entry")}
	}
	bin, err := os.ReadFile(filepath.Join(buildDir, filepath.FromSlash(binRel)))
	if err != nil {
		return "", 0, err
	}
	if sum := sha256.Sum256(bin); hex.EncodeToString(sum[:]) != want.SHA256 || int64(len(bin)) != want.Size {
		return "", 0, fmt.Errorf("regtool: %s does not match the manifest hash; run hash again", binRel)
	}
	entries := []packEntry{{"plugin.json", 0o644, mb}, {binRel, 0o755, bin}}
	entries = append(entries, sigs...)
	files, err := filepath.Glob(filepath.Join(buildDir, "files", "*"))
	if err != nil {
		return "", 0, err
	}
	sort.Strings(files)
	for _, f := range files {
		st, err := os.Lstat(f)
		if err != nil {
			return "", 0, err
		}
		if !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return "", 0, err
		}
		entries = append(entries, packEntry{"files/" + filepath.Base(f), 0o644, b})
	}
	contracts, rawContracts, err := capability.ReadDir(filepath.Join(buildDir, "contracts"))
	if err != nil {
		return "", 0, err
	}
	if err := capability.CheckPins(m, contracts); err != nil {
		return "", 0, fmt.Errorf("regtool: %w; run hash again", err)
	}
	for k, b := range rawContracts {
		entries = append(entries, packEntry{"contracts/" + k + ".json", 0o644, b})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name: e.name, Mode: e.mode, Size: int64(len(e.data)), ModTime: time.Unix(0, 0),
			Typeflag: tar.TypeReg, Format: tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return "", 0, err
		}
		if _, err := tw.Write(e.data); err != nil {
			return "", 0, err
		}
	}
	if err := tw.Close(); err != nil {
		return "", 0, err
	}
	if err := gz.Close(); err != nil {
		return "", 0, err
	}
	if err := writeAtomic(out, buf.Bytes()); err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), int64(buf.Len()), nil
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
