package plugincheck

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DigestSchema is the version of the source digest layout.
const DigestSchema = 2

// SourceFile reports whether the slash-separated path rel, relative to a plugin directory, is part of the source digest.
func SourceFile(rel string) bool {
	return !strings.HasSuffix(rel, "_test.go") && !strings.HasSuffix(rel, ".md") && rel != "meta.json"
}

// SkipSourceDir reports whether the directory rel, relative to a plugin directory, is left out of the source digest.
func SkipSourceDir(rel string) bool {
	return rel == "dist" || path.Base(rel) == "testdata"
}

// SourceDigest is the schema 2 sha256 of the Go version and every shipped source file under pluginDir.
func SourceDigest(pluginDir, goVersion string) (string, error) {
	var rels []string
	err := filepath.WalkDir(pluginDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pluginDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != pluginDir && SkipSourceDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink not allowed", p)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", p)
		}
		if !SourceFile(rel) {
			return nil
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(rels)
	h := sha256.New()
	fmt.Fprintf(h, "trinetra-source %d\n", DigestSchema)
	fmt.Fprintf(h, "go %s\n", goVersion)
	for _, rel := range rels {
		b, err := os.ReadFile(filepath.Join(pluginDir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write([]byte(rel + "\x00" + strconv.Itoa(len(b)) + "\x00"))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
