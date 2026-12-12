package protocol

import (
	"fmt"
	"math"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// CheckSeriesName is the rule the host applies to one published metric: the name matches manifest.MetricPattern, does not start with the plugin's own id and a dot (the host adds that prefix), and the value is finite.
func CheckSeriesName(pluginID, name string, v float64) error {
	switch {
	case !manifest.MetricPattern.MatchString(name):
		return fmt.Errorf("metric name %q must match %s", name, manifest.MetricPattern)
	case strings.HasPrefix(name, pluginID+"."):
		return fmt.Errorf("metric name %q must not start with the plugin id %q (the host adds it)", name, pluginID)
	case math.IsNaN(v) || math.IsInf(v, 0):
		return fmt.Errorf("metric %q value must be finite", name)
	}
	return nil
}
