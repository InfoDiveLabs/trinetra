package pluginsdk_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func TestSDKCapSeriesRoundTrip(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	h.SetCapSeries("checks@1", map[string][]pluginsdk.SeriesPoint{
		"check.web.up": {{TS: 1, Avg: 1}}, "check.db.up": {{TS: 1, Avg: 0}},
	})
	got, trunc, err := p.CapSeries("checks@1", "check.*.up", 0, 10, 0)
	if err != nil || trunc || len(got) != 2 || got["check.web.up"][0].Avg != 1 {
		t.Fatalf("%v %v", got, err)
	}
	got, trunc, err = p.CapSeries("checks@1", "check.web.up", 0, 10, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("literal: %v %v", got, err)
	}
}

func TestSDKCapSeriesReportsTruncation(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	h.SetCapSeries("checks@1", map[string][]pluginsdk.SeriesPoint{"check.web.up": {{TS: 1}}})
	h.SetCapTruncated("checks@1", true)
	got, trunc, err := p.CapSeries("checks@1", "check.*.up", 0, 10, 0)
	if err != nil || !trunc || len(got) != 1 {
		t.Fatalf("%v %v %v", got, trunc, err)
	}
}

func TestSDKErrorsAreSentinels(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	h.SetCapUnavailable("checks@1", "no provider installed")
	_, _, err := p.CapSeries("checks@1", "check.*.up", 0, 10, 0)
	if !errors.Is(err, pluginsdk.ErrUnavailable) || !errors.Is(err, plugin.ErrUnavailable) ||
		!strings.Contains(err.Error(), "checks@1 is not available: no provider installed") {
		t.Fatalf("%v", err)
	}
	if errors.Is(err, pluginsdk.ErrPermissionDenied) {
		t.Fatal("wrong sentinel")
	}
	for _, s := range []error{pluginsdk.ErrUnavailable, pluginsdk.ErrPermissionDenied, pluginsdk.ErrProvider, pluginsdk.ErrRateLimited, pluginsdk.ErrDeadline} {
		if s == nil {
			t.Fatal("nil sentinel")
		}
	}
}
