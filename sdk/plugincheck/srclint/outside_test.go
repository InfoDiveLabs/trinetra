package srclint

import "testing"

func TestOutside(t *testing.T) {
	cases := []struct {
		name, body string
		bad        bool
	}{
		{"readfile up", `os.ReadFile("../uptime/contracts/checks@1.json")`, true},
		{"join dotdot", `filepath.Join("..", "x")`, true},
		{"join middle", `filepath.Join("a", "x/../../y")`, true},
		{"namespaces literal", "parseNamespaces([]byte(`[{\"ns\":\"../etc\"}]`))", false},
		{"dots in name", `os.ReadFile("testdata/a..b")`, false},
		{"computed", `os.ReadFile(p + "/../x")`, false},
		{"unwatched func", `fmt.Sprint("../x")`, false},
		{"walkdir", `filepath.WalkDir("../x", nil)`, true},
		{"dirfs", `os.DirFS("..")`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "a_test.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"path/filepath\"\n)\n\nvar _, _, _ = fmt.Sprint, os.Stat, filepath.Join\n\nfunc f() { _ = "+c.body+" }\n")
			fs, err := Outside(dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.bad {
				eq(t, fs, "outside-dir")
			} else {
				eq(t, fs)
			}
		})
	}
}

func TestOutsideForms(t *testing.T) {
	cases := []struct {
		name, file, src string
		bad             bool
	}{
		{"aliased os", "a.go", "package main\n\nimport o \"os\"\n\nvar _, _ = o.ReadFile(\"../x\")\n", true},
		{"dot os", "a.go", "package main\n\nimport . \"os\"\n\nvar _, _ = ReadFile(\"../x\")\n", true},
		{"dot filepath", "a.go", "package main\n\nimport . \"path/filepath\"\n\nvar _ = Join(\"..\", \"x\")\n", true},
		{"dot os safe path", "a.go", "package main\n\nimport . \"os\"\n\nvar _, _ = ReadFile(\"x/a..b\")\n", false},
		{"bare name without dot import", "a.go", "package main\n\nfunc ReadFile(string) {}\n\nfunc f() { ReadFile(\"../x\") }\n", false},
		{"paren literal", "a.go", "package main\n\nimport \"os\"\n\nvar _, _ = os.ReadFile((\"../x\"))\n", true},
		{"non-test file", "main.go", "package main\n\nimport \"os\"\n\nvar _, _ = os.ReadFile(\"a/../../x\")\n", true},
		{"shadowed alias", "a.go", "package main\n\nimport o \"os\"\n\nvar _, _ = o.ReadFile(\"x\")\nvar _ = os.ReadFile\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.file, c.src)
			fs, err := Outside(dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.bad {
				eq(t, fs, "outside-dir")
			} else {
				eq(t, fs)
			}
		})
	}
}
