package rollout

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	s := DefaultSettings()
	if s.Mode != ModeManual || s.CanaryTag != "canary" || s.CanaryCount != 1 || s.BatchSize != "25%" ||
		s.Soak.D() != 10*time.Minute || s.CanarySoak.D() != 30*time.Minute || s.NodeTimeout.D() != 20*time.Minute ||
		s.MaxFailures != 0 || !s.IncludeMaster || !s.Window.IsZero() {
		t.Fatalf("defaults wrong: %+v", s)
	}
	if err := s.Validate(Limits{}); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Settings)
		want string
	}{
		{"mode", func(s *Settings) { s.Mode = "sometimes" }, "mode"},
		{"canary tag", func(s *Settings) { s.CanaryTag = "Bad Tag" }, "canary_tag"},
		{"canary count high", func(s *Settings) { s.CanaryCount = 11 }, "canary_count"},
		{"canary count neg", func(s *Settings) { s.CanaryCount = -1 }, "canary_count"},
		{"batch zero", func(s *Settings) { s.BatchSize = "0" }, "batch_size"},
		{"batch junk", func(s *Settings) { s.BatchSize = "many" }, "batch_size"},
		{"batch pct zero", func(s *Settings) { s.BatchSize = "0%" }, "batch_size"},
		{"batch pct over", func(s *Settings) { s.BatchSize = "101%" }, "batch_size"},
		{"soak low", func(s *Settings) { s.Soak = Duration(30 * time.Second) }, "soak"},
		{"canary soak below soak", func(s *Settings) { s.CanarySoak = Duration(5 * time.Minute) }, "canary_soak"},
		{"node timeout low", func(s *Settings) { s.NodeTimeout = Duration(2 * time.Minute) }, "node_timeout"},
		{"max failures", func(s *Settings) { s.MaxFailures = 101 }, "max_failures"},
		{"window tz", func(s *Settings) { s.Window = Window{From: "01:00", To: "02:00", TZ: "Mars/Base"} }, "window"},
		{"window time", func(s *Settings) { s.Window = Window{From: "25:00", To: "02:00", TZ: "UTC"} }, "window"},
		{"window equal", func(s *Settings) { s.Window = Window{From: "01:00", To: "01:00", TZ: "UTC"} }, "window"},
		{"window weekday", func(s *Settings) { s.Window = Window{Weekdays: []int{7}, From: "01:00", To: "02:00"} }, "window"},
		{"window half", func(s *Settings) { s.Window = Window{From: "01:00"} }, "window"},
	}
	for _, c := range cases {
		s := DefaultSettings()
		c.mod(&s)
		err := s.Validate(Limits{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want mention of %q", c.name, err, c.want)
		}
	}
	for _, ok := range []string{"1", "3", "25%", "100%", "1%"} {
		s := DefaultSettings()
		s.BatchSize = ok
		if err := s.Validate(Limits{}); err != nil {
			t.Errorf("batch %q: %v", ok, err)
		}
	}
	s := DefaultSettings()
	s.Window = Window{Weekdays: []int{1, 2}, From: "22:00", To: "02:00", TZ: "Asia/Kolkata"}
	if err := s.Validate(Limits{}); err != nil {
		t.Errorf("valid window: %v", err)
	}
}

func TestParseBatchSize(t *testing.T) {
	cases := []struct {
		in    string
		n     int
		pct   bool
		valid bool
	}{{"3", 3, false, true}, {"25%", 25, true, true}, {"0", 0, false, false}, {"x", 0, false, false}, {"", 0, false, false}}
	for _, c := range cases {
		n, pct, err := ParseBatchSize(c.in)
		if (err == nil) != c.valid || (c.valid && (n != c.n || pct != c.pct)) {
			t.Errorf("%q: n=%d pct=%v err=%v", c.in, n, pct, err)
		}
	}
}

func TestValidateMinSoakOverride(t *testing.T) {
	s := DefaultSettings()
	s.Soak = Duration(5 * time.Second)
	s.CanarySoak = Duration(5 * time.Second)
	s.NodeTimeout = Duration(time.Minute)
	if err := s.Validate(Limits{}); err == nil {
		t.Fatal("default limits must reject 5s soak")
	}
	if err := s.Validate(Limits{MinSoak: 5 * time.Second, MinNodeTimeout: time.Minute}); err != nil {
		t.Fatalf("override: %v", err)
	}
	s.Soak = Duration(4 * time.Second)
	if err := s.Validate(Limits{MinSoak: 5 * time.Second, MinNodeTimeout: time.Minute}); err == nil {
		t.Fatal("below override must fail")
	}
}

func TestSettingsJSON(t *testing.T) {
	b, err := json.Marshal(DefaultSettings())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"soak":"10m0s"`) {
		t.Fatalf("durations must marshal as strings: %s", b)
	}
	var back Settings
	if err := json.Unmarshal(b, &back); err != nil || back.Soak.D() != 10*time.Minute {
		t.Fatalf("round trip: %v %+v", err, back)
	}
}
