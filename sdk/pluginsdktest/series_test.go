package pluginsdktest

import (
	"math"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFakeHostAppliesTheHostSeriesRule(t *testing.T) {
	h := New(t, "gpu", nil, nil)
	for _, name := range []string{"temp", "gpu.temp", "Upper", "a/b", "", strings.Repeat("a", 97)} {
		for _, v := range []float64{1, math.NaN()} {
			resp := h.gate(protocol.PublishRequest{Metrics: map[string]float64{name: v}})
			if want := protocol.CheckSeriesName("gpu", name, v) == nil; (resp.Accepted == 1) != want {
				t.Errorf("%q=%v: fake accepted=%d, host rule ok=%v", name, v, resp.Accepted, want)
			}
		}
	}
	if resp := h.gate(protocol.PublishRequest{Metrics: map[string]float64{"gpu.temp": 1}}); len(resp.Rejected) != 1 {
		t.Errorf("own-id prefix not rejected: %+v", resp)
	}
}
