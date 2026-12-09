package pluginsdk_test

import (
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestSDKPingRoundTrip(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermNetICMP}, nil)
	h.SetPing(func(r protocol.PingRequest) (protocol.PingResponse, error) {
		return protocol.PingResponse{Addr: r.Host, Sent: r.Count, Received: 1, RTTMicros: []int64{420, -1}}, nil
	})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	got, err := p.Ping(protocol.PingRequest{Host: "10.0.0.1", Count: 2})
	if err != nil || got.Addr != "10.0.0.1" || got.Sent != 2 || got.RTTMicros[0] != 420 || got.RTTMicros[1] != -1 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSDKPingDeniedWithoutGrant(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.Ping(protocol.PingRequest{Host: "10.0.0.1"}); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
}

func TestSDKSlowPingDoesNotStallOtherCalls(t *testing.T) {
	h := pluginsdktest.New(t, "probe", []manifest.Permission{manifest.PermNetICMP, manifest.PermMetricsPublish}, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	h.SetPing(func(r protocol.PingRequest) (protocol.PingResponse, error) {
		close(entered)
		<-release
		return protocol.PingResponse{Addr: r.Host}, nil
	})
	defer close(release)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	go func() { _, _ = p.Ping(protocol.PingRequest{Host: "10.0.0.1", Count: 1}) }()
	<-entered
	done := make(chan error, 1)
	go func() { _, err := p.Publish(time.Now().Unix(), map[string]float64{"x": 1}); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Publish waited behind a slow Ping")
	}
}
