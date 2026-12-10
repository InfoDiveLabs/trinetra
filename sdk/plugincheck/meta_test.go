package plugincheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMetaRejectsPlaceholder(t *testing.T) {
	for _, c := range []struct {
		maintainers string
		want        int
	}{
		{`"your-github-login"`, 1},
		{`"@Your-GitHub-Login"`, 1},
		{`"real", "your-github-login"`, 1},
		{`"real"`, 0},
	} {
		dir := t.TempDir()
		meta := `{"origin": "community", "maintainers": [` + c.maintainers + `], "security_contact": "https://example.com/x"}`
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
		var got []Finding
		for _, f := range metaFindings(dir, "Someone") {
			if f.Rule == "meta" && strings.Contains(f.Msg, "placeholder") {
				got = append(got, f)
			}
		}
		if len(got) != c.want {
			t.Fatalf("%s: %v (all: %v)", c.maintainers, got, metaFindings(dir, "Someone"))
		}
	}
}
