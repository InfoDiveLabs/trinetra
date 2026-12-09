package plugin_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

var update = flag.Bool("update", false, "rewrite testdata/extract/golden.json")

type goldenEntry struct {
	Consent  string `json:"consent"`
	Identity string `json:"identity"`
}

func TestExtractionKeepsDigests(t *testing.T) {
	files, err := filepath.Glob("testdata/extract/*.json")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]goldenEntry{}
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		if id == "golden" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := manifest.DecodeSource(raw)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		ident, err := m.IdentityJSON()
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		sum := sha256.Sum256(ident)
		got[id] = goldenEntry{Consent: plugin.ConsentDigest(m, m.Permissions, ""), Identity: hex.EncodeToString(sum[:])}
	}
	if len(got) != 14 {
		t.Fatalf("%d manifests, want 14", len(got))
	}
	path := filepath.Join("testdata", "extract", "golden.json")
	if *update {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]goldenEntry
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for id, g := range got {
		if want[id] != g {
			t.Errorf("%s: got %+v, want %+v", id, g, want[id])
		}
	}
	for id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("%s: in golden.json but not in testdata", id)
		}
	}
}
