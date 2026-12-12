package protocol

import (
	"math"
	"strings"
	"testing"
)

func TestCheckSeriesName(t *testing.T) {
	for _, c := range []struct {
		name string
		v    float64
		ok   bool
	}{
		{"temp", 1, true}, {"a.b-c_d", 1, true}, {"gpu.temp", 1, false}, {"gpux.temp", 1, true},
		{"Upper", 1, false}, {"", 1, false}, {"a/b", 1, false}, {strings.Repeat("a", 97), 1, false},
		{"temp", math.NaN(), false}, {"temp", math.Inf(-1), false},
	} {
		if got := CheckSeriesName("gpu", c.name, c.v) == nil; got != c.ok {
			t.Errorf("%q=%v: ok=%v, want %v", c.name, c.v, got, c.ok)
		}
	}
}
