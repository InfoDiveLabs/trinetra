package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateOriginRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "update")
	s := State{
		Pending: &Pending{Version: "0.5.1", From: "0.5.0", Deadline: 42, Origin: "fleet:r1"},
		Last:    &Result{Version: "0.5.0", From: "0.4.9", Outcome: "committed", At: 1, Origin: "fleet:r0"},
	}
	if err := SaveState(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(dir)
	if err != nil || got.Pending.Origin != "fleet:r1" || got.Last.Origin != "fleet:r0" {
		t.Fatalf("reload: %+v %v", got, err)
	}
	old := `{"pending":{"version":"0.5.1","from":"0.5.0","deadline":1,"files":["trinetra"]},"last":{"version":"0.5.0","from":"0.4.9","outcome":"committed","at":1,"notified":true}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = LoadState(dir)
	if err != nil || got.Pending.Origin != "" || got.Last.Origin != "" || got.Pending.Version != "0.5.1" {
		t.Fatalf("old state: %+v %v", got, err)
	}
}

func TestValidAssetNameExported(t *testing.T) {
	for name, want := range map[string]bool{
		"trinetra-linux-amd64": true, "manifest.json": true,
		"": false, ".": false, "..": false, "a/b": false, `a\b`: false, "../x": false,
	} {
		if got := ValidAssetName(name); got != want {
			t.Errorf("ValidAssetName(%q) = %v, want %v", name, got, want)
		}
	}
}
