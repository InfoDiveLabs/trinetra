package trinetra

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"
)

func registryPluginSrc(t *testing.T, id string) string {
	t.Helper()
	reg := os.Getenv("TRINETRA_REGISTRY_DIR")
	if reg == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("set TRINETRA_REGISTRY_DIR to a trinetra-plugins checkout")
		}
		t.Skip("set TRINETRA_REGISTRY_DIR to a trinetra-plugins checkout")
	}
	src, err := filepath.Abs(filepath.Join(reg, "plugins", id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "plugin.json")); err != nil {
		t.Fatal(err)
	}
	_, self, _, _ := runtime.Caller(0)
	sdk := filepath.Join(filepath.Dir(self), "..", "..", "sdk")
	mod, err := os.ReadFile(filepath.Join(sdk, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go\s+(\S+)`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("no go directive in sdk/go.mod")
	}
	work := filepath.Join(t.TempDir(), "go.work")
	body := "go " + string(m[1]) + "\n\nuse (\n\t" + strconv.Quote(src) + "\n\t" + strconv.Quote(sdk) + "\n)\n"
	if err := os.WriteFile(work, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", work)
	return src
}
