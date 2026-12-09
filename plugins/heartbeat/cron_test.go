package main

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCronNext(t *testing.T) {
	utc := time.UTC
	ny := mustLoc(t, "America/New_York")
	kol := mustLoc(t, "Asia/Kolkata")
	cases := []struct {
		name, spec string
		loc        *time.Location
		after      string
		want       string
	}{
		{"every minute", "* * * * *", utc, "2026-01-01 10:00", "2026-01-01 10:01"},
		{"step", "*/15 * * * *", utc, "2026-01-01 10:07", "2026-01-01 10:15"},
		{"step rolls hour", "*/15 * * * *", utc, "2026-01-01 10:45", "2026-01-01 11:00"},
		{"list", "5,35 * * * *", utc, "2026-01-01 10:05", "2026-01-01 10:35"},
		{"range", "0 9-17 * * *", utc, "2026-01-01 17:00", "2026-01-02 09:00"},
		{"range step", "0 9-17/4 * * *", utc, "2026-01-01 09:00", "2026-01-01 13:00"},
		{"start step", "10/20 * * * *", utc, "2026-01-01 10:10", "2026-01-01 10:30"},
		{"daily", "30 2 * * *", utc, "2026-01-01 02:30", "2026-01-02 02:30"},
		{"month", "0 0 1 3 *", utc, "2026-03-01 00:00", "2027-03-01 00:00"},
		{"dow sunday as 0", "0 0 * * 0", utc, "2026-01-01 00:00", "2026-01-04 00:00"},
		{"dow sunday as 7", "0 0 * * 7", utc, "2026-01-01 00:00", "2026-01-04 00:00"},
		{"dow names", "0 8 * * mon-fri", utc, "2026-01-02 08:00", "2026-01-05 08:00"},
		{"month names", "0 0 1 jan,jul *", utc, "2026-01-01 00:00", "2026-07-01 00:00"},
		{"dom or dow when both set", "0 0 13 * fri", utc, "2026-02-01 00:00", "2026-02-06 00:00"},
		{"leap day", "0 0 29 2 *", utc, "2026-01-01 00:00", "2028-02-29 00:00"},
		{"@hourly", "@hourly", utc, "2026-01-01 10:20", "2026-01-01 11:00"},
		{"@daily", "@daily", utc, "2026-01-01 10:20", "2026-01-02 00:00"},
		{"@weekly", "@weekly", utc, "2026-01-01 00:00", "2026-01-04 00:00"},
		{"@monthly", "@monthly", utc, "2026-01-15 00:00", "2026-02-01 00:00"},
		{"@yearly", "@yearly", utc, "2026-01-15 00:00", "2027-01-01 00:00"},
		{"timezone offset", "0 3 * * *", kol, "2026-01-01 03:00", "2026-01-02 03:00"},
		{"dst spring: gap time runs after the jump", "30 2 * * *", ny, "2026-03-07 02:30", "2026-03-08 03:30"},
		{"dst spring: next day normal", "30 2 * * *", ny, "2026-03-08 03:30", "2026-03-09 02:30"},
		{"dst spring: hourly continues", "0 * * * *", ny, "2026-03-08 01:00", "2026-03-08 03:00"},
		{"dst fall: hourly", "0 * * * *", ny, "2026-11-01 00:00", "2026-11-01 01:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cr, err := ParseCron(c.spec, c.loc)
			if err != nil {
				t.Fatal(err)
			}
			after := at(t, c.loc, c.after)
			got := cr.Next(after)
			if want := at(t, c.loc, c.want); !got.Equal(want) {
				t.Fatalf("Next(%s) = %s, want %s", after, got, want)
			}
		})
	}
}

func TestCronFallBackRunsOnce(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	cr, err := ParseCron("30 1 * * *", ny)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	if got := cr.Next(first.Add(-time.Minute)); !got.Equal(first) {
		t.Fatalf("first 01:30 = %s, want %s", got, first)
	}
	if got, want := cr.Next(first), time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("after the first 01:30 = %s, want %s", got, want)
	}
}

func TestCronParseErrors(t *testing.T) {
	bad := []string{
		"", "   ", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *",
		"* * * 13 *", "* * * * 8", "a * * * *", "*/0 * * * *", "5-1 * * * *", "1,,2 * * * *", "1- * * * *",
		"*/ * * * *", "@never", "-1 * * * *", "1-2-3 * * * *", "*/x * * * *", "\x00\xff * * * *",
	}
	for _, s := range bad {
		if _, err := ParseCron(s, time.UTC); err == nil {
			t.Errorf("ParseCron(%q) accepted", s)
		}
	}
}

func TestCronNeverMatches(t *testing.T) {
	cr, err := ParseCron("0 0 31 2 *", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if got := cr.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Fatalf("Feb 31 matched %s", got)
	}
}
