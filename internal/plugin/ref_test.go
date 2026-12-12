package plugin

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestCheckRef(t *testing.T) {
	m := manifest.Manifest{Contributes: manifest.Contributes{Slots: []manifest.SlotDecl{{Slot: manifest.SlotNavPage, ID: "main", Title: "Main"}}}}
	for _, ref := range []string{"https://example.com/x", "trinetra:settings", "trinetra:page/main", "trinetra:page/main?check=db1", "trinetra:core/alerts", "trinetra:core/container?name=web"} {
		if err := CheckRef(ref, m); err != nil {
			t.Errorf("%q: %v", ref, err)
		}
	}
	for _, ref := range []string{"javascript:alert(1)", "http://example.com", "https://user:pw@example.com", "https://10.0.0.1/", "//example.com", "https://b\u00fccher.example/", "https://a..b/",
		"trinetra:page/other", "trinetra:page/other?check=db1", "trinetra:page/main?a=1&b=2", "trinetra:page/main?check=", "trinetra:core/nope", "trinetra:core/container?name=" + strings.Repeat("a", protocol.MaxLinkURL), "https://example.com/" + strings.Repeat("a", protocol.MaxLinkURL)} {
		if err := CheckRef(ref, m); err == nil {
			t.Errorf("%.60q accepted", ref)
		}
	}
}
