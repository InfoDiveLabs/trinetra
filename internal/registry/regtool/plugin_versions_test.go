package regtool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var versionConst = regexp.MustCompile(`(?m)^\s*(?:const\s+)?version\s*=\s*"([^"]+)"`)

func TestFirstPartyPluginVersionMatchesManifest(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("..", "..", "..", "plugins", "*", "plugin.json"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no plugins found: %v", err)
	}
	for _, mf := range dirs {
		dir := filepath.Dir(mf)
		raw, err := os.ReadFile(mf)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", mf, err)
		}
		src, err := os.ReadFile(filepath.Join(dir, "main.go"))
		if err != nil {
			t.Fatal(err)
		}
		got := versionConst.FindSubmatch(src)
		if got == nil {
			t.Errorf("%s: no version constant in main.go", filepath.Base(dir))
			continue
		}
		if string(got[1]) != m.Version {
			t.Errorf("%s: main.go version %q, plugin.json %q", filepath.Base(dir), got[1], m.Version)
		}
	}
}
