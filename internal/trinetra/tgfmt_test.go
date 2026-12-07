package trinetra

import (
	"strings"
	"testing"
)

func TestMeterBar(t *testing.T) {
	cases := []struct {
		pct  float64
		want string
	}{
		{0, "░░░░░░░░░░"},
		{2, "█░░░░░░░░░"},
		{77, "███████░░░"},
		{100, "██████████"},
		{140, "██████████"},
		{-5, "░░░░░░░░░░"},
	}
	for _, c := range cases {
		if got := meterBar(c.pct, 10); got != c.want {
			t.Errorf("meterBar(%v) = %q, want %q", c.pct, got, c.want)
		}
	}
}

func TestSparkline(t *testing.T) {
	if got := sparkline([]float64{0, 50, 100}, 0, 100); got != "▁▄█" {
		t.Errorf("sparkline = %q", got)
	}
	if got := sparkline(nil, 0, 100); got != "" {
		t.Errorf("empty sparkline = %q", got)
	}
	if got := sparkline([]float64{5, 5}, 5, 5); got != "▁▁" {
		t.Errorf("flat sparkline = %q", got)
	}
}

func TestPreTableAlignsAndEscapes(t *testing.T) {
	got := preTable("lr", [][]string{{"/", "5%"}, {"/var<x>", "100%"}})
	want := "<pre>\n/          5%\n/var&lt;x&gt;  100%\n</pre>"
	if got != want {
		t.Errorf("preTable =\n%q\nwant\n%q", got, want)
	}
}

func TestHumanSpan(t *testing.T) {
	cases := map[int64]string{
		5: "5s", 65: "1m 5s", 3600: "1h 0m", 3*3600 + 120: "3h 2m", 90000: "1d 1h", 40 * 86400: "40d 0h",
	}
	for sec, want := range cases {
		if got := humanSpan(sec); got != want {
			t.Errorf("humanSpan(%d) = %q, want %q", sec, got, want)
		}
	}
}

func TestSevDot(t *testing.T) {
	if sevDot(false, false) != "🟢" || sevDot(true, false) != "🟡" || sevDot(true, true) != "🔴" || sevDot(false, true) != "🔴" {
		t.Error("sevDot mapping wrong")
	}
}

func TestCardHeader(t *testing.T) {
	if got := cardHeader("💾", "Disks <1>"); got != "<b>💾 Disks &lt;1&gt;</b>" {
		t.Errorf("cardHeader = %q", got)
	}
	if strings.Count(cardHeader("x", "y"), "<b>") != 1 {
		t.Error("unbalanced")
	}
}
