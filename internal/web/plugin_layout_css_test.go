package web

import (
	"strings"
	"testing"
)

func styleCSS(t *testing.T) string {
	t.Helper()
	b, err := assetsFS.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPluginHostSectionHasCardSpacing(t *testing.T) {
	if !strings.Contains(styleCSS(t), ".plugin-section{margin-top:14px}") {
		t.Error("plugin host sections need the grid gap as top margin")
	}
}

