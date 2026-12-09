package main

import (
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNextDaily(t *testing.T) {
	s := Schedule{Hour: 9, Loc: time.UTC}
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	if got, want := s.Next(now), time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("before the time: %v", got)
	}
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	if got, want := s.Next(at), time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("exactly at the time must move on: %v", got)
	}
}

func TestNextWeekly(t *testing.T) {
	s := Schedule{Weekly: true, Hour: 9, Weekday: time.Monday, Loc: time.UTC}
	tue := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if got, want := s.Next(tue), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC); !got.Equal(want) || got.Weekday() != time.Monday {
		t.Errorf("next = %v", got)
	}
	mon := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	if got := s.Next(mon); got.Day() != 14 {
		t.Errorf("same-day Monday before 09:00: %v", got)
	}
	if got, want := s.Prev(tue), time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("prev = %v", got)
	}
}

func TestSpringForwardKeepsWallClock(t *testing.T) {
	ny := zone(t, "America/New_York")
	s := Schedule{Hour: 9, Loc: ny}
	sat := time.Date(2026, 3, 7, 9, 0, 0, 0, ny)
	next := s.Next(sat)
	if next.Day() != 8 || next.Hour() != 9 {
		t.Fatalf("next = %v", next)
	}
	if d := next.Sub(sat); d != 23*time.Hour {
		t.Errorf("spring-forward day should be 23h long, got %v", d)
	}
	if after := s.Next(next); after.Day() != 9 || after.Hour() != 9 {
		t.Errorf("after = %v", after)
	}
}

func TestFallBackKeepsWallClock(t *testing.T) {
	ny := zone(t, "America/New_York")
	s := Schedule{Hour: 9, Loc: ny}
	sat := time.Date(2026, 10, 31, 9, 0, 0, 0, ny)
	next := s.Next(sat)
	if next.Day() != 1 || next.Hour() != 9 || next.Sub(sat) != 25*time.Hour {
		t.Errorf("next = %v (%v after)", next, next.Sub(sat))
	}
}

func TestNonexistentLocalTimeStillRunsOncePerDay(t *testing.T) {
	ny := zone(t, "America/New_York")
	s := Schedule{Hour: 2, Minute: 30, Loc: ny}
	from := time.Date(2026, 3, 7, 3, 0, 0, 0, ny)
	n1 := s.Next(from)
	if y, m, d := n1.In(ny).Date(); y != 2026 || m != 3 || d != 8 {
		t.Fatalf("gap day was skipped: %v", n1)
	}
	if n2 := s.Next(n1); n2.In(ny).Day() != 9 {
		t.Errorf("the gap day ran twice or the next day was lost: %v then %v", n1, n2)
	}
}

func TestAmbiguousLocalTimeRunsOnce(t *testing.T) {
	ny := zone(t, "America/New_York")
	s := Schedule{Hour: 1, Minute: 30, Loc: ny}
	from := time.Date(2026, 10, 31, 12, 0, 0, 0, ny)
	n1 := s.Next(from)
	n2 := s.Next(n1)
	if n1.In(ny).Day() != 1 || n2.In(ny).Day() != 2 {
		t.Errorf("fall-back day ran twice or skipped: %v %v", n1, n2)
	}
}

func TestDueMissedRun(t *testing.T) {
	s := Schedule{Hour: 9, Loc: time.UTC}
	d := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, time.UTC) }
	yesterday := d(9, 0).Add(-24 * time.Hour)

	if _, ok := s.Due(d(8, 0), yesterday); ok {
		t.Error("due before the scheduled time")
	}
	if _, ok := s.Due(d(9, 1), yesterday); !ok {
		t.Error("not due just after the scheduled time")
	}
	if _, ok := s.Due(d(14, 59), yesterday); !ok {
		t.Error("a run missed by under 6h must be sent on start")
	}
	if _, ok := s.Due(d(15, 0), yesterday); ok {
		t.Error("a run missed by 6h or more must be skipped")
	}
	if _, ok := s.Due(d(9, 1), d(9, 0)); ok {
		t.Error("already sent for this slot")
	}
	if _, ok := s.Due(d(9, 1), d(9, 0).Add(-time.Second)); !ok {
		t.Error("sent just before the slot must still be due")
	}
}

func TestParsers(t *testing.T) {
	for _, bad := range []string{"", "9:00", "24:00", "09:60", "ab:cd", "09-00", "09:00:00"} {
		if _, _, err := ParseClock(bad); err == nil {
			t.Errorf("ParseClock(%q) accepted", bad)
		}
	}
	if h, m, err := ParseClock("07:05"); err != nil || h != 7 || m != 5 {
		t.Errorf("ParseClock = %d %d %v", h, m, err)
	}
	if d, err := ParseWeekday("fri"); err != nil || d != time.Friday {
		t.Errorf("ParseWeekday = %v %v", d, err)
	}
	if _, err := ParseWeekday("xx"); err == nil {
		t.Error("ParseWeekday accepted garbage")
	}
	if _, err := ParseZone("Mars/Base"); err == nil {
		t.Error("ParseZone accepted garbage")
	}
	if l, err := ParseZone(""); err != nil || l != time.Local {
		t.Errorf("empty zone = %v %v", l, err)
	}
	if _, err := ParseZone("Asia/Kolkata"); err != nil {
		t.Error(err)
	}
}
