package pluginsdk_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func TestHandleDeliverRoutesByKind(t *testing.T) {
	h := pluginsdktest.New(t, "chan", []pluginsdk.Permission{pluginsdk.PermAlertsDeliver}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	var gotTeams, gotMatrix []string
	p.HandleDeliver("teams", func(_ context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
		gotTeams = append(gotTeams, s["url"]+"|"+a.Title)
		return nil
	})
	p.HandleDeliver("matrix", func(_ context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
		gotMatrix = append(gotMatrix, a.Key)
		return errors.New("room not found")
	})
	h.Start(p)

	if err := h.Deliver("teams", map[string]string{"url": "https://t"}, pluginsdk.DeliverAlert{Title: "Disk", Key: "disk:/"}); err != nil {
		t.Fatal(err)
	}
	if len(gotTeams) != 1 || gotTeams[0] != "https://t|Disk" || len(gotMatrix) != 0 {
		t.Fatalf("teams=%v matrix=%v", gotTeams, gotMatrix)
	}
	err := h.Deliver("matrix", nil, pluginsdk.DeliverAlert{Key: "k1"})
	if err == nil || err.Error() != "room not found" || len(gotMatrix) != 1 || gotMatrix[0] != "k1" {
		t.Fatalf("err=%v matrix=%v", err, gotMatrix)
	}
}

func TestUnknownKindErrors(t *testing.T) {
	h := pluginsdktest.New(t, "chan", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	p.HandleDeliver("teams", func(context.Context, map[string]string, pluginsdk.DeliverAlert) error { return nil })
	h.Start(p)
	err := h.Deliver("pagerduty", nil, pluginsdk.DeliverAlert{})
	if err == nil || !strings.Contains(err.Error(), `"pagerduty"`) {
		t.Fatalf("%v", err)
	}
}
