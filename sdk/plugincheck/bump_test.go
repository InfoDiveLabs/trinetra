package plugincheck

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func bumpRoot(t *testing.T, gover, version string) string {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".go-version":                gover + "\n",
		"plugins/uptime/plugin.json": `{"id":"uptime","version":"` + version + `"}`,
		"plugins/uptime/main.go":     "package main\n",
		"plugins/uptime/x_test.go":   "package main\n",
		"plugins/disk/plugin.json":   `{"id":"disk","version":"1.0.0"}`,
		"plugins/disk/main.go":       "package main\n",
	})
	return root
}

var bumpIDs = []string{"disk", "uptime"}

func TestBumpCheck(t *testing.T) {
	t.Run("unchanged", func(t *testing.T) {
		f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0"), bumpIDs)
		if err != nil || len(f) != 0 {
			t.Fatalf("got %v, %v", f, err)
		}
	})
	t.Run("source", func(t *testing.T) {
		base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
		writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
		f, err := BumpCheck(base, head, bumpIDs)
		want := []BumpFinding{{ID: "uptime", BaseVersion: "0.4.0", HeadVersion: "0.4.0", Reason: "source"}}
		if err != nil || !reflect.DeepEqual(f, want) {
			t.Fatalf("got %+v, %v", f, err)
		}
		writeTree(t, head, map[string]string{"plugins/uptime/plugin.json": `{"id":"uptime","version":"0.4.1"}`})
		if f, err = BumpCheck(base, head, bumpIDs); err != nil || len(f) != 0 {
			t.Fatalf("after bump got %+v, %v", f, err)
		}
	})
	t.Run("toolchain", func(t *testing.T) {
		f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.6", "0.4.0"), bumpIDs)
		if err != nil || len(f) != 2 || f[0].ID != "disk" || f[1].ID != "uptime" || f[0].Reason != "toolchain" || f[1].Reason != "toolchain" {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("only listed ids", func(t *testing.T) {
		f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.6", "0.4.0"), []string{"disk"})
		if err != nil || len(f) != 1 || f[0].ID != "disk" {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("test and meta only", func(t *testing.T) {
		base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
		writeTree(t, head, map[string]string{"plugins/uptime/x_test.go": "package main // edit\n", "plugins/uptime/meta.json": "{}"})
		if f, err := BumpCheck(base, head, bumpIDs); err != nil || len(f) != 0 {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("downgrade", func(t *testing.T) {
		f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.3.9"), bumpIDs)
		if err != nil || len(f) != 1 || f[0].Reason != "downgrade" {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("new plugin", func(t *testing.T) {
		base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
		writeTree(t, head, map[string]string{"plugins/fresh/plugin.json": `{"id":"fresh","version":"0.1.0"}`, "plugins/fresh/main.go": "package main\n"})
		if err := os.RemoveAll(filepath.Join(base, "plugins", "disk")); err != nil {
			t.Fatal(err)
		}
		if f, err := BumpCheck(base, head, append([]string{"fresh"}, bumpIDs...)); err != nil || len(f) != 0 {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("prerelease", func(t *testing.T) {
		base, head := bumpRoot(t, "1.27.5", "0.4.0-beta.1"), bumpRoot(t, "1.27.5", "0.4.0")
		writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
		if f, err := BumpCheck(base, head, bumpIDs); err != nil || len(f) != 0 {
			t.Fatalf("release over prerelease: %+v, %v", f, err)
		}
		base, head = bumpRoot(t, "1.27.5", "0.4.0-beta.1"), bumpRoot(t, "1.27.5", "0.4.0-beta.1")
		writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
		if f, err := BumpCheck(base, head, bumpIDs); err != nil || len(f) != 1 || f[0].Reason != "source" {
			t.Fatalf("equal prerelease: %+v, %v", f, err)
		}
	})
	noGoVersion := func(t *testing.T, version string) string {
		base := bumpRoot(t, "1.27.5", version)
		if err := os.Remove(filepath.Join(base, ".go-version")); err != nil {
			t.Fatal(err)
		}
		return base
	}
	t.Run("new plugin, base has no .go-version", func(t *testing.T) {
		base := noGoVersion(t, "0.4.0")
		if err := os.RemoveAll(filepath.Join(base, "plugins", "uptime")); err != nil {
			t.Fatal(err)
		}
		if f, err := BumpCheck(base, bumpRoot(t, "1.27.5", "0.4.0"), []string{"uptime"}); err != nil || f != nil {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("higher version, base has no .go-version", func(t *testing.T) {
		if f, err := BumpCheck(noGoVersion(t, "0.4.0"), bumpRoot(t, "1.27.5", "0.4.1"), []string{"uptime"}); err != nil || f != nil {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("downgrade, base has no .go-version", func(t *testing.T) {
		f, err := BumpCheck(noGoVersion(t, "0.4.0"), bumpRoot(t, "1.27.5", "0.3.9"), []string{"uptime"})
		if err != nil || len(f) != 1 || f[0].Reason != "downgrade" {
			t.Fatalf("got %+v, %v", f, err)
		}
	})
	t.Run("equal version, base has no .go-version", func(t *testing.T) {
		_, err := BumpCheck(noGoVersion(t, "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0"), []string{"uptime"})
		if err == nil || !strings.Contains(err.Error(), ".go-version") {
			t.Fatalf("got %v", err)
		}
	})
}
