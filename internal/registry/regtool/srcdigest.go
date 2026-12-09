package regtool

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// GoVersion returns the toolchain directive of a go.mod without its go prefix, else the go directive.
func GoVersion(gomodPath string) (string, error) {
	b, err := os.ReadFile(gomodPath)
	if err != nil {
		return "", err
	}
	var goDir, toolchain string
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		switch f[0] {
		case "go":
			goDir = f[1]
		case "toolchain":
			if f[1] != "default" {
				toolchain = strings.TrimPrefix(f[1], "go")
			}
		}
	}
	if toolchain != "" {
		return toolchain, nil
	}
	if goDir != "" {
		return goDir, nil
	}
	return "", fmt.Errorf("%s: no go or toolchain directive", gomodPath)
}

// SourceDigest is the sha256 of the Go version and every shipped source file under pluginDir.
func SourceDigest(pluginDir, goVersion string) (string, error) {
	var rels []string
	err := filepath.WalkDir(pluginDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" && p != pluginDir {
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
		if strings.HasSuffix(d.Name(), "_test.go") || strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		rel, err := filepath.Rel(pluginDir, p)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(rels)
	h := sha256.New()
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
