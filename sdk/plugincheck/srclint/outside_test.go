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
