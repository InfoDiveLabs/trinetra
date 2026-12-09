package regtool

import (
	"os"
	"path/filepath"
	"testing"
)

func bumpRoot(t *testing.T, gover, version string) string {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":                     "module x\n\ngo " + gover + "\n",
		"plugins/uptime/plugin.json": `{"id":"uptime","version":"` + version + `"}`,
		"plugins/uptime/main.go":     "package main\n",
		"plugins/uptime/x_test.go":   "package main\n",
		"plugins/_shared/main.go":    "package shared\n",
		"plugins/disk/plugin.json":   `{"id":"disk","version":"1.0.0"}`,
		"plugins/disk/main.go":       "package main\n",
	})
	return root
}

func TestBumpCheckUnchanged(t *testing.T) {
	f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0"))
	if err != nil || len(f) != 0 {
		t.Fatalf("got %v, %v", f, err)
	}
}

func TestBumpCheckSourceChange(t *testing.T) {
	base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
	writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
	f, err := BumpCheck(base, head)
	if err != nil || len(f) != 1 || f[0].ID != "uptime" || f[0].Reason != "source" || f[0].BaseVersion != "0.4.0" || f[0].HeadVersion != "0.4.0" {
		t.Fatalf("got %+v, %v", f, err)
	}
	writeTree(t, head, map[string]string{"plugins/uptime/plugin.json": `{"id":"uptime","version":"0.4.1"}`})
	f, err = BumpCheck(base, head)
	if err != nil || len(f) != 0 {
		t.Fatalf("after bump got %+v, %v", f, err)
	}
}

func TestBumpCheckToolchain(t *testing.T) {
	f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.6", "0.4.0"))
	if err != nil || len(f) != 2 || f[0].ID != "disk" || f[1].ID != "uptime" || f[0].Reason != "toolchain" || f[1].Reason != "toolchain" {
		t.Fatalf("got %+v, %v", f, err)
	}
}

func TestBumpCheckTestOnlyChange(t *testing.T) {
	base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
	writeTree(t, head, map[string]string{"plugins/uptime/x_test.go": "package main // edit\n"})
	f, err := BumpCheck(base, head)
	if err != nil || len(f) != 0 {
		t.Fatalf("got %+v, %v", f, err)
	}
}

func TestBumpCheckDowngrade(t *testing.T) {
	f, err := BumpCheck(bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.3.9"))
	if err != nil || len(f) != 1 || f[0].Reason != "downgrade" {
		t.Fatalf("got %+v, %v", f, err)
	}
}

func TestBumpCheckNewPlugin(t *testing.T) {
	base, head := bumpRoot(t, "1.27.5", "0.4.0"), bumpRoot(t, "1.27.5", "0.4.0")
	writeTree(t, head, map[string]string{"plugins/fresh/plugin.json": `{"id":"fresh","version":"0.1.0"}`, "plugins/fresh/main.go": "package main\n"})
	if err := os.RemoveAll(filepath.Join(base, "plugins", "disk")); err != nil {
		t.Fatal(err)
	}
	f, err := BumpCheck(base, head)
	if err != nil || len(f) != 0 {
		t.Fatalf("got %+v, %v", f, err)
	}
}

func TestBumpCheckPrerelease(t *testing.T) {
	base, head := bumpRoot(t, "1.27.5", "0.4.0-beta.1"), bumpRoot(t, "1.27.5", "0.4.0")
	writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
	f, err := BumpCheck(base, head)
	if err != nil || len(f) != 0 {
		t.Fatalf("release over prerelease: %+v, %v", f, err)
	}
	base, head = bumpRoot(t, "1.27.5", "0.4.0-beta.1"), bumpRoot(t, "1.27.5", "0.4.0-beta.1")
	writeTree(t, head, map[string]string{"plugins/uptime/main.go": "package main // edit\n"})
	f, err = BumpCheck(base, head)
	if err != nil || len(f) != 1 || f[0].Reason != "source" {
		t.Fatalf("equal prerelease: %+v, %v", f, err)
	}
}
