package plugincheck

import "testing"

func TestSourceFile(t *testing.T) {
	for rel, want := range map[string]bool{
		"main.go": true, "sub/x.go": true, "go.mod": true, "plugin.json": true, "files/a.txt": true,
		"main_test.go": false, "sub/y_test.go": false, "README.md": false, "docs/a.md": false, "meta.json": false, "sub/meta.json": true,
	} {
		if SourceFile(rel) != want {
			t.Errorf("SourceFile(%q) != %v", rel, want)
		}
	}
	if !SkipSourceDir("testdata") || !SkipSourceDir("sub/testdata") || !SkipSourceDir("dist") || SkipSourceDir("sub/dist") || SkipSourceDir("files") {
		t.Error("SkipSourceDir")
	}
}
