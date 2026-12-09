package srclint

import (
	"strings"
	"testing"
)

const modPath = "github.com/InfoDiveLabs/trinetra-plugins/plugins/demo"

func TestImports(t *testing.T) {
	cases := []struct {
		name, file, imp, alias string
		bad                    bool
	}{
		{"stdlib", "main.go", "net/http", "_", false},
		{"sdk", "main.go", "github.com/InfoDiveLabs/trinetra/sdk/pluginsdk", "_", false},
		{"own subpackage", "main.go", modPath + "/internal/x", "_", false},
		{"own root", "main.go", modPath, "_", false},
		{"daemon internal in test", "main_test.go", "github.com/InfoDiveLabs/" + "trinetra/internal/plugin", "_", true},
		{"third party", "main.go", "github.com/x/y", "_", true},
		{"x/net", "main.go", "golang.org/x/net", "_", true},
		{"sdk prefix lookalike", "main.go", "github.com/InfoDiveLabs/" + "trinetra/sdkevil/x", "_", true},
		{"own testdata package", "main.go", modPath + "/testdata/x", "_", true},
		{"sdk testdata", "main.go", "github.com/InfoDiveLabs/" + "trinetra/sdk/testdata/x", "_", true},
		{"stdlib lookalike testdata", "main.go", "testdata/x", "_", true},
		{"sibling prefix", "main.go", modPath + "x/y", "_", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.file, "package main\n\nimport "+c.alias+" \""+c.imp+"\"\n")
			fs, err := Imports(dir, modPath)
			if err != nil {
				t.Fatal(err)
			}
			if c.bad {
				eq(t, fs, "imports")
			} else {
				eq(t, fs)
			}
		})
	}
}

func TestImportsSkipsTestdataAndWalksSubdirs(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ok.go", "package main\n")
	mkdir(t, dir, "testdata")
	write(t, dir, "testdata/x.go", "package x\n\nimport _ \"github.com/x/y\"\n")
	mkdir(t, dir, "sub")
	write(t, dir, "sub/s.go", "package sub\n\nimport _ \"github.com/x/y\"\n")
	fs, err := Imports(dir, modPath)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, fs, "imports")
}

func TestImportsForms(t *testing.T) {
	cases := []struct {
		name, src string
		want      []string
	}{
		{"cgo", "package main\n\nimport \"C\"\n", []string{"imports"}},
		{"cgo aliased", "package main\n\nimport c \"C\"\n\nvar _ = c.int\n", []string{"imports"}},
		{"dot import", "package main\n\nimport . \"github.com/x/y\"\n", []string{"imports"}},
		{"aliased import", "package main\n\nimport z \"golang.org/x/net\"\n\nvar _ = z.A\n", []string{"imports"}},
		{"dot stdlib", "package main\n\nimport . \"strings\"\n\nvar _ = ToUpper\n", nil},
		{"aliased sdk", "package main\n\nimport s \"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk\"\n\nvar _ = s.New\n", nil},
		{"build ignore still scanned", "//go:build ignore\n\npackage main\n\nimport _ \"github.com/x/y\"\n", []string{"imports"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "main.go", c.src)
			fs, err := Imports(dir, modPath)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, fs, c.want...)
		})
	}
}

func TestImportsCgoMessage(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "main.go", "package main\n\nimport \"C\"\n")
	fs, _ := Imports(dir, modPath)
	if len(fs) != 1 || !strings.Contains(fs[0].Msg, "cgo is not allowed") {
		t.Fatalf("got %v", fs)
	}
}
