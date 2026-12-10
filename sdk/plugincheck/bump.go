package plugincheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
)

// BumpFinding is a plugin whose source or toolchain changed without a higher version.
type BumpFinding struct{ ID, BaseVersion, HeadVersion, Reason string }

// BumpCheck compares the named plugins of two roots and reports those needing a version bump.
func BumpCheck(baseRoot, headRoot string, ids []string) ([]BumpFinding, error) {
	headGo, err := readGoVersion(headRoot)
	if err != nil {
		return nil, err
	}
	var baseGo string
	baseGoVersion := func() (string, error) {
		if baseGo != "" {
			return baseGo, nil
		}
		v, err := readGoVersion(baseRoot)
		if err != nil {
			return "", err
		}
		baseGo = v
		return v, nil
	}
	var out []BumpFinding
	for _, id := range ids {
		if strings.HasPrefix(id, "_") {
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
		hv, err := semver.Parse(headVer)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		bv, err := semver.Parse(baseVer)
		if err != nil {
			return nil, fmt.Errorf("%s: base: %w", id, err)
		}
		cmp := semver.Compare(hv, bv)
		f := BumpFinding{ID: id, BaseVersion: baseVer, HeadVersion: headVer}
		if cmp < 0 {
			f.Reason = "downgrade"
			out = append(out, f)
			continue
		}
		if cmp > 0 {
			continue
		}
		bgo, err := baseGoVersion()
		if err != nil {
			return nil, err
		}
		bd, err := SourceDigest(baseDir, bgo)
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

var goVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func readGoVersion(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, ".go-version"))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !goVersionRe.MatchString(v) {
		return "", fmt.Errorf("%s: %q is not X.Y.Z", filepath.Join(root, ".go-version"), v)
	}
	return v, nil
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
