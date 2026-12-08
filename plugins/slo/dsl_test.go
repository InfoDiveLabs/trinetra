package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseGood(t *testing.T) {
	for in, want := range map[string]Good{
		"< 500": {OpLT, 500}, "<=500": {OpLE, 500}, "> 0": {OpGT, 0}, ">= 0.5": {OpGE, 0.5},
		"== 1": {OpEQ, 1}, "!= 0": {OpNE, 0}, "  < -3.5 ": {OpLT, -3.5},
	} {
		got, err := ParseGood(in)
		if err != nil || got != want {
			t.Errorf("ParseGood(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "<", "500", "= 1", "=> 1", "< abc", "< NaN", "< Inf", "<< 1", "\x00\xff"} {
		if _, err := ParseGood(in); err == nil {
			t.Errorf("ParseGood(%q) accepted", in)
		}
	}
}

func TestParseObjective(t *testing.T) {
	o, err := ParseObjective(`web series=plugin.uptime.check.web.up good="== 1" target=99.9 window=30d`)
	if err != nil {
		t.Fatal(err)
	}
	if o.Name != "web" || o.Series != "plugin.uptime.check.web.up" || o.Good != (Good{OpEQ, 1}) || o.Target != 99.9 || o.Window != 30*24*time.Hour {
		t.Fatalf("objective = %+v", o)
	}
	if b := o.Budget(); b < 0.000999 || b > 0.001001 {
		t.Fatalf("budget = %v", b)
	}
}

func TestParseObjectiveErrors(t *testing.T) {
	ok := `series=a good="< 5" target=99 window=7d`
	for in, want := range map[string]string{
		"":                                   "empty",
		"   ":                                "empty",
		`Web ` + ok:                          "name",
		`web series=a good="< 5" target=99`:  "missing window",
		`web series=a good="< 5" window=7d`:  "missing target",
		`web good="< 5" target=99 window=7d`: "missing series",
		`web series=a target=99 window=7d`:   "missing good",
		`web ` + ok + ` target=98`:           "set twice",
		`web ` + ok + ` extra=1`:             "unknown key",
		`web ` + ok + ` stray`:               "key=value",
		`web series=a good="< 5 target=99 window=7d`:     "unterminated",
		`web series=A! good="< 5" target=99 window=7d`:   "series",
		`web series=a good="~ 5" target=99 window=7d`:    "good",
		`web series=a good="< 5" target=100 window=7d`:   "target",
		`web series=a good="< 5" target=0 window=7d`:     "target",
		`web series=a good="< 5" target=abc window=7d`:   "target",
		`web series=a good="< 5" target=99 window=5m`:    "window",
		`web series=a good="< 5" target=99 window=1000d`: "window",
		`web series=a good="< 5" target=99 window=soon`:  "duration",
		"\x00\xff\"": "",
	} {
		_, err := ParseObjective(in)
		if err == nil {
			t.Errorf("%q accepted", in)
		} else if !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %q lacks %q", in, err, want)
		}
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"30d": 720 * time.Hour, "6h": 6 * time.Hour, "2w": 336 * time.Hour, "90m": 90 * time.Minute, "1h30m": 90 * time.Minute} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "d", "-1d", "1.5d", "xd"} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) accepted", in)
		}
	}
}
