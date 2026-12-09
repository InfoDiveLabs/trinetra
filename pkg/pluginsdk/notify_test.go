package pluginsdk_test

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestSDKNotifySendsReport(t *testing.T) {
	h := pluginsdktest.New(t, "digest", []manifest.Permission{manifest.PermNotifySend}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if err := p.Notify("Weekly digest", "all quiet", "info"); err != nil {
		t.Fatal(err)
	}
	got := h.Notified()
	if len(got) != 1 || got[0].Title != "Weekly digest" || got[0].Body != "all quiet" || got[0].Severity != "info" {
		t.Fatalf("%+v", got)
	}
}

func TestSDKNotifyDeniedWithoutGrant(t *testing.T) {
	h := pluginsdktest.New(t, "digest", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if err := p.Notify("t", "b", "info"); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
	if len(h.Notified()) != 0 {
		t.Fatal("recorded a denied notify")
	}
}
