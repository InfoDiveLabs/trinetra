package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron is a parsed 5-field cron expression bound to a time zone.
type Cron struct {
	min, hour, dom, month, dow uint64
	domAny, dowAny             bool
	loc                        *time.Location
}

var cronAliases = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
	"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dowNames   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// ParseCron parses minute hour day-of-month month day-of-week (steps, ranges, lists, names) or an @alias.
func ParseCron(spec string, loc *time.Location) (*Cron, error) {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, "@") {
		exp, ok := cronAliases[strings.ToLower(spec)]
		if !ok {
			return nil, fmt.Errorf("unknown schedule %q", spec)
		}
		spec = exp
	}
	f := strings.Fields(spec)
	if len(f) != 5 {
		return nil, fmt.Errorf("cron needs 5 fields, got %d", len(f))
	}
	c := &Cron{loc: loc}
	var err error
	if c.min, err = parseField(f[0], 0, 59, nil); err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	if c.hour, err = parseField(f[1], 0, 23, nil); err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	if c.dom, err = parseField(f[2], 1, 31, nil); err != nil {
		return nil, fmt.Errorf("day of month: %w", err)
	}
	if c.month, err = parseField(f[3], 1, 12, monthNames); err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	if c.dow, err = parseField(f[4], 0, 7, dowNames); err != nil {
		return nil, fmt.Errorf("day of week: %w", err)
	}
	if c.dow&(1<<7) != 0 {
		c.dow |= 1
	}
	c.dow &^= 1 << 7
	c.domAny, c.dowAny = f[2][0] == '*', f[4][0] == '*'
	return c, nil
}

func parseField(s string, lo, hi int, names map[string]int) (uint64, error) {
	var bits uint64
	for _, item := range strings.Split(s, ",") {
		b, err := parseItem(item, lo, hi, names)
		if err != nil {
			return 0, err
		}
		bits |= b
	}
	return bits, nil
}

func parseItem(item string, lo, hi int, names map[string]int) (uint64, error) {
	rng, stepStr, hasStep := strings.Cut(item, "/")
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepStr)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("bad step %q", stepStr)
		}
		step = n
	}
	start, end := lo, hi
	if rng != "*" {
		a, b, isRange := strings.Cut(rng, "-")
		var err error
		if start, err = parseValue(a, lo, hi, names); err != nil {
			return 0, err
		}
		end = start
		if isRange {
			if end, err = parseValue(b, lo, hi, names); err != nil {
				return 0, err
			}
			if end < start {
				return 0, fmt.Errorf("range %q runs backwards", rng)
			}
		} else if hasStep {
			end = hi
		}
	}
	var bits uint64
	for v := start; v <= end; v += step {
		bits |= 1 << uint(v)
	}
	return bits, nil
}

func parseValue(s string, lo, hi int, names map[string]int) (int, error) {
	if n, ok := names[strings.ToLower(s)]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || s[0] == '+' || s[0] == '-' {
		return 0, fmt.Errorf("bad value %q", s)
	}
	if n < lo || n > hi {
		return 0, fmt.Errorf("%d out of range %d-%d", n, lo, hi)
	}
	return n, nil
}

func (c *Cron) dayMatches(d time.Time) bool {
	if c.month&(1<<uint(d.Month())) == 0 {
		return false
	}
	domOK := c.dom&(1<<uint(d.Day())) != 0
	dowOK := c.dow&(1<<uint(d.Weekday())) != 0
	if !c.domAny && !c.dowAny {
		return domOK || dowOK
	}
	return domOK && dowOK
}

// Next returns the first scheduled time strictly after t, or the zero time when none falls within 8 years.
// A wall-clock time skipped by a DST jump runs once, at the time the Go zone rules give it.
func (c *Cron) Next(t time.Time) time.Time {
	t = t.In(c.loc)
	y, m, d := t.Date()
	for i := 0; i < 366*8; i++ {
		day := time.Date(y, m, d+i, 12, 0, 0, 0, c.loc)
		if !c.dayMatches(day) {
			continue
		}
		yy, mm, dd := day.Date()
		for h := 0; h < 24; h++ {
			if c.hour&(1<<uint(h)) == 0 {
				continue
			}
			for mi := 0; mi < 60; mi++ {
				if c.min&(1<<uint(mi)) == 0 {
					continue
				}
				cand := time.Date(yy, mm, dd, h, mi, 0, 0, c.loc)
				if gh, gm := cand.Hour(), cand.Minute(); gh != h || gm != mi {
					cand = cand.Add(time.Duration((h-gh)*60+(mi-gm)) * time.Minute)
				}
				if cand.After(t) {
					return cand
				}
			}
		}
	}
	return time.Time{}
}
