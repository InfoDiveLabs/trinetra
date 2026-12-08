package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const missedGrace = 6 * time.Hour

// Schedule is when the report goes out: every day, or on one weekday, at a wall-clock time in Loc.
type Schedule struct {
	Weekly  bool
	Hour    int
	Minute  int
	Weekday time.Weekday
	Loc     *time.Location
}

// ParseClock parses HH:MM (24-hour).
func ParseClock(s string) (hour, minute int, err error) {
	bad := fmt.Errorf("use HH:MM, for example 09:00")
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, 0, bad
	}
	hour, e1 := strconv.Atoi(h)
	minute, e2 := strconv.Atoi(m)
	if e1 != nil || e2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, bad
	}
	return hour, minute, nil
}

// ParseWeekday parses a weekday by its first three letters or full name, case-insensitively.
func ParseWeekday(s string) (time.Weekday, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) >= 3 {
		for d := time.Sunday; d <= time.Saturday; d++ {
			if strings.HasPrefix(strings.ToLower(d.String()), s) {
				return d, nil
			}
		}
	}
	return 0, fmt.Errorf("use Mon, Tue, Wed, Thu, Fri, Sat or Sun")
}

// ParseZone loads an IANA zone; empty means the host's local zone.
func ParseZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q; use an IANA name such as Europe/Berlin", name)
	}
	return loc, nil
}

func (s Schedule) at(day time.Time) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, s.Hour, s.Minute, 0, 0, s.Loc)
}

func (s Schedule) matches(day time.Time) bool {
	return !s.Weekly || day.Weekday() == s.Weekday
}

// Next is the first scheduled run strictly after t. Candidates are built per calendar date, so a
// daylight-saving change moves the instant but never skips or repeats a day.
func (s Schedule) Next(t time.Time) time.Time {
	day := t.In(s.Loc)
	for i := 0; i < 9; i++ {
		d := day.AddDate(0, 0, i)
		if c := s.at(d); c.After(t) && s.matches(d) {
			return c
		}
	}
	return time.Time{}
}

// Prev is the last scheduled run at or before t.
func (s Schedule) Prev(t time.Time) time.Time {
	day := t.In(s.Loc)
	for i := 0; i < 9; i++ {
		d := day.AddDate(0, 0, -i)
		if c := s.at(d); !c.After(t) && s.matches(d) {
			return c
		}
	}
	return time.Time{}
}

// Period is how far back a report looks.
func (s Schedule) Period() time.Duration {
	if s.Weekly {
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// Due returns the scheduled run owed at now: the latest one is newer than lastSent and less than
// missedGrace old. A run missed by longer is skipped; the next one is waited for.
func (s Schedule) Due(now, lastSent time.Time) (time.Time, bool) {
	prev := s.Prev(now)
	if prev.IsZero() || !prev.After(lastSent) || now.Sub(prev) >= missedGrace {
		return time.Time{}, false
	}
	return prev, true
}
