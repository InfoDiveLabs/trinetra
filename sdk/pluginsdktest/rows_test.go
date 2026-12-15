package pluginsdktest

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestRenderRowsRefusesBadResults(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var mode atomic.Value
	p.HandleRows("c", func(ctx context.Context, req pluginsdk.RowsRequest) (map[string]protocol.Cell, error) {
		switch mode.Load() {
		case "unrequested":
			return map[string]protocol.Cell{"zz": pluginsdk.TextCell("1")}, nil
		case "long":
			return map[string]protocol.Cell{"a": pluginsdk.TextCell(strings.Repeat("x", 121))}, nil
		case "slow":
			time.Sleep(2 * time.Second)
			return nil, nil
		case "panic":
			panic("boom")
		}
		return map[string]protocol.Cell{"a": pluginsdk.TextCell("ok")}, nil
	})
	h.Start(p)
	rows := []protocol.RowRef{{Key: "a"}}
	for m, want := range map[string]string{"unrequested": "unrequested key", "long": "row cell", "panic": "panic"} {
		mode.Store(m)
		if _, err := h.RenderRows("c", rows, manifest.RoleViewer); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", m, err)
		}
	}
	mode.Store("ok")
	if out, err := h.RenderRows("c", rows, manifest.RoleViewer); err != nil || out.Cells["a"].Text != "ok" {
		t.Fatalf("after panic: %+v %v", out, err)
	}
	mode.Store("slow")
	start := time.Now()
	_, err := h.RenderRows("c", rows, manifest.RoleViewer)
	if !errors.Is(err, protocol.ErrDeadline) {
		t.Fatalf("slow: %v", err)
	}
	if d := time.Since(start); d > protocol.RenderRowsTimeout+500*time.Millisecond {
		t.Fatalf("slow call took %v", d)
	}
}

func TestRowsWithoutHandler(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	h.Start(p)
	out, err := h.RenderRows("none", []protocol.RowRef{{Key: "a"}}, manifest.RoleAdmin)
	if err != nil || len(out.Cells) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestFakeRenderAcceptsHostRefs(t *testing.T) {
	h := New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: ManifestJSON("probe")})
	var cur atomic.Value
	p.HandleSlot("s", func(context.Context, protocol.SlotRequest) ([]protocol.Widget, error) {
		return []protocol.Widget{pluginsdk.Link("", "", protocol.Link{Label: "a", URL: cur.Load().(string)})}, nil
	})
	h.Start(p)
	for _, ref := range []string{pluginsdk.RefSettings(), pluginsdk.RefPage("checks"), pluginsdk.RefCore("monitoring"),
		pluginsdk.RefCore("container", "name", "web 1"), pluginsdk.RefCore("alert", "key", "a&x=1"), pluginsdk.RefCore("error", "id", "ab12"),
		pluginsdk.RefCore("fleet")} {
		cur.Store(ref)
		if _, err := h.Render("s", protocol.SlotContext{}); err != nil {
			t.Errorf("%s refused: %v", ref, err)
		}
	}
	for _, ref := range []string{"trinetra:core/users", "trinetra:core/alert?key=a&x=1", "trinetra:core/alert", "trinetra:core/alerts?key=a",
		"trinetra:page/", "trinetra:page/Bad Id", "trinetra:settings/x", "trinetra:core/container?id=web"} {
		cur.Store(ref)
		if _, err := h.Render("s", protocol.SlotContext{}); err == nil {
			t.Errorf("%s accepted", ref)
		}
	}
}
