package regtool

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// BumpFinding is a first-party plugin whose source or toolchain changed without a higher version.
type BumpFinding struct{ ID, BaseVersion, HeadVersion, Reason string }

// BumpCheck compares the plugins of two roots (each holding go.mod and plugins/) and reports those needing a version bump.
func BumpCheck(baseRoot, headRoot string) ([]BumpFinding, error) {
	baseGo, err := GoVersion(filepath.Join(baseRoot, "go.mod"))
	if err != nil {
		return nil, err
	}
	headGo, err := GoVersion(filepath.Join(headRoot, "go.mod"))
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(headRoot, "plugins"))
	if err != nil {
		return nil, err
	}
	var out []BumpFinding
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || strings.HasPrefix(id, "_") {
			continue
		}
		headDir := filepath.Join(headRoot, "plugins", id)
		baseDir := filepath.Join(baseRoot, "plugins", id)
		headVer, err := manifestVersion(headDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		baseVer, err := manifestVersion(baseDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		hv, err := update.ParseVersion(headVer)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		bv, err := update.ParseVersion(baseVer)
		if err != nil {
			return nil, fmt.Errorf("%s: base: %w", id, err)
		}
		cmp := update.CompareVersions(hv, bv)
		f := BumpFinding{ID: id, BaseVersion: baseVer, HeadVersion: headVer}
		if cmp < 0 {
			f.Reason = "downgrade"
			out = append(out, f)
			continue
		}
		if cmp > 0 {
			continue
		}
		bd, err := SourceDigest(baseDir, baseGo)
		if err != nil {
			return nil, err
		}
		hd, err := SourceDigest(headDir, headGo)
		if err != nil {
			return nil, err
		}
		if bd == hd {
			continue
		}
		f.Reason = "source"
		if bd2, err := SourceDigest(baseDir, headGo); err == nil && bd2 == hd {
			f.Reason = "toolchain"
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func manifestVersion(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return "", err
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	return m.Version, nil
}
