package web

import (
	"strings"
	"testing"
)

func TestSidebarNavScrollsWithoutFadeAndCompactsAtShortHeights(t *testing.T) {
	b, err := assetsFS.ReadFile("assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	i := strings.Index(css, "\n.nav{")
	if i < 0 {
		t.Fatal("no .nav rule")
	}
	rule := css[i : i+strings.Index(css[i:], "}")]
	if strings.Contains(rule, "mask-image") {
		t.Errorf(".nav fades its last entries out with a mask: %s", rule)
	}
	if !strings.Contains(rule, "overflow-y:auto") || !strings.Contains(rule, "scrollbar-width:thin") {
		t.Errorf(".nav must scroll with a visible thin scrollbar: %s", rule)
	}
	if !strings.Contains(css, "@media (min-width:1025px) and (max-height:960px)") {
		t.Error("no compact sidebar rule for short viewports")
	}
}
