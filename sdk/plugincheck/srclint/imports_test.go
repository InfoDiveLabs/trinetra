package srclint

import "testing"

const modPath = "github.com/InfoDiveLabs/trinetra-plugins/plugins/demo"

func TestImports(t *testing.T) {
	cases := []struct {
		name, file, imp string
		bad             bool
	}{
		{"stdlib", "main.go", "net/http", false},
		{"sdk", "main.go", "github.com/InfoDiveLabs/trinetra/sdk/pluginsdk", false},
		{"own subpackage", "main.go", modPath + "/internal/x", false},
		{"own root", "main.go", modPath, false},
		{"daemon internal in test", "main_test.go", "github.com/InfoDiveLabs/" + "trinetra/internal/plugin", true},
		{"third party", "main.go", "github.com/x/y", true},
		{"x/net", "main.go", "golang.org/x/net", true},
		{"sibling prefix", "main.go", modPath + "x/y", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.file, "package main\n\nimport _ \""+c.imp+"\"\n")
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
