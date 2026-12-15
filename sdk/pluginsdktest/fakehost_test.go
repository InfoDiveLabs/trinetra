package pluginsdktest

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFakeBrokerTableCoversEveryTicketedMethod(t *testing.T) {
	n := 0
	for method, perms := range protocol.MethodPermissions {
		for _, p := range perms {
			if !manifest.InfoOf(p).Ticketed() {
				continue
			}
			n++
			row, ok := brokerCalls[method]
			if !ok {
				t.Errorf("%s needs %s, which is ticketed, and has no brokerCalls row", method, p)
				continue
			}
			if got, _, _, _ := row([]byte(`{}`)); got != p {
				t.Errorf("%s: row reports %s, want %s", method, got, p)
			}
		}
	}
	if n == 0 {
		t.Fatal("no ticketed method found")
	}
	for method := range brokerCalls {
		if _, ok := protocol.MethodPermissions[method]; !ok {
			t.Errorf("brokerCalls row %s is not a host method", method)
		}
	}
}

func TestFakeRenderRefusesBadLink(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var cur atomic.Pointer[[]protocol.Link]
	p.HandleSlot("s", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Link("t", "x", *cur.Load()...)}, nil
	})
	h.Start(p)
	ok := protocol.Link{Label: "a", URL: "https://github.com/"}
	cur.Store(&[]protocol.Link{ok, ok, ok, ok})
	if _, err := h.Render("s", protocol.SlotContext{}); err != nil {
		t.Fatalf("good links refused: %v", err)
	}
	long := "https://github.com/" + strings.Repeat("a", protocol.MaxLinkURL-len("https://github.com/")+1)
	bad := map[string][]protocol.Link{
		"http":     {{Label: "a", URL: "http://github.com/"}},
		"js":       {{Label: "a", URL: "javascript:alert(1)"}},
		"userinfo": {{Label: "a", URL: "https://user@github.com/"}},
		"long":     {{Label: "a", URL: long}},
		"label":    {{Label: "", URL: "https://github.com/"}},
		"label80":  {{Label: strings.Repeat("a", protocol.MaxLinkLabel+1), URL: "https://github.com/"}},
		"upper":    {{Label: "a", URL: "HTTPS://github.com/"}},
		"nohost":   {{Label: "a", URL: "https:///x"}},
		"space":    {{Label: "a", URL: "https://github.com/a b"}},
		"control":  {{Label: "a", URL: "https://github.com/a\x01"}},
		"five":     {ok, ok, ok, ok, ok},
		"none":     {},
	}
	if len(long) != protocol.MaxLinkURL+1 {
		t.Fatal(len(long))
	}
	for name, l := range bad {
		cur.Store(&l)
		if _, err := h.Render("s", protocol.SlotContext{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
