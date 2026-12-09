package plugincheck_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

func TestLintWithoutSourceSkipsSourceRules(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"plugin.json": `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.0","permissions":["metrics.publish"],"binaries":[],"contributes":{}}`,
		"main.go":     "package main\n\nimport \"net/http\"\n\nfunc f() { _, _ = http.Get(\"x\") }\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(fs []plugincheck.Finding, rule string) bool {
		for _, f := range fs {
			if f.Rule == rule {
				return true
			}
		}
		return false
	}
	fs, err := plugincheck.Lint(dir, plugincheck.ModeAuthor, plugincheck.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if has(fs, "perm-undeclared") || has(fs, "perm-unused") {
		t.Fatalf("nil Source ran source rules: %v", fs)
	}
	fs, err = plugincheck.Lint(dir, plugincheck.ModeAuthor, plugincheck.Options{Source: srclint.Source})
	if err != nil {
		t.Fatal(err)
	}
	if !has(fs, "perm-undeclared") || !has(fs, "perm-unused") {
		t.Fatalf("srclint.Source findings missing: %v", fs)
	}
}
