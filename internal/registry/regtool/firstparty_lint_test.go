package regtool

import (
	"path/filepath"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/lint"
)

func TestFirstPartyPluginsLintClean(t *testing.T) {
	dirs, err := filepath.Glob("../../../plugins/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no plugins found: %v", err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			fs, err := lint.Dir(dir, lint.ModeRegistry)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				t.Error(f)
			}
		})
	}
}
