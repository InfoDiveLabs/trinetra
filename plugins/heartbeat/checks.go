package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxChecks    = 100
	defaultGrace = time.Minute
	minEvery     = 10 * time.Second
	tokenLen     = 24
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Check is one expected check-in: either every period or on a cron schedule, with a grace window.
type Check struct {
	Name  string
	Every time.Duration
	Cron  *Cron
	Spec  string
	TZ    string
	Grace time.Duration
}

// Token returns the secret path segment that identifies check name in ping URLs.
func Token(secret, name string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(name))
	return hex.EncodeToString(m.Sum(nil))[:tokenLen]
}

// Due returns when the next success is expected after base.
func (c Check) Due(base time.Time) time.Time {
	if c.Cron != nil {
		return c.Cron.Next(base)
	}
	return base.Add(c.Every)
}

// Schedule is a short description for the page.
func (c Check) Schedule() string {
	if c.Cron != nil {
		return c.Spec + " (" + c.TZ + ")"
	}
	return "every " + c.Every.String()
}

func splitFields(line string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inQuote, has := false, false
	for _, r := range line {
		switch {
		case r == '"':
			inQuote, has = !inQuote, true
		case (r == ' ' || r == '\t') && !inQuote:
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if inQuote {
		return nil, fmt.Errorf("unterminated quote")
	}
	if has {
		out = append(out, cur.String())
	}
	return out, nil
}

// ParseCheck parses `<name> every=<dur> [grace=<dur>]` or `<name> cron="<expr>" [tz=<zone>] [grace=<dur>]`.
func ParseCheck(line string) (Check, error) {
	f, err := splitFields(line)
	if err != nil {
		return Check{}, err
	}
	if len(f) == 0 {
		return Check{}, fmt.Errorf("empty line")
	}
	c := Check{Name: f[0], Grace: defaultGrace, TZ: "UTC"}
	if !utf8.ValidString(c.Name) || !namePattern.MatchString(c.Name) {
		return Check{}, fmt.Errorf("name %q must be lowercase letters, digits, - or _ (max 64)", c.Name)
	}
	seen := map[string]bool{}
	var tzSet bool
	for _, kv := range f[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return Check{}, fmt.Errorf("%q is not key=value", kv)
		}
		if seen[k] {
			return Check{}, fmt.Errorf("%s given twice", k)
		}
		seen[k] = true
		switch k {
		case "every":
			d, err := time.ParseDuration(v)
			if err != nil {
				return Check{}, fmt.Errorf("every: %v", err)
			}
			if d < minEvery {
				return Check{}, fmt.Errorf("every must be at least %s", minEvery)
			}
			c.Every = d
		case "grace":
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				return Check{}, fmt.Errorf("grace must be a duration of zero or more")
			}
			c.Grace = d
		case "cron":
			c.Spec = v
		case "tz":
			c.TZ, tzSet = v, true
		default:
			return Check{}, fmt.Errorf("unknown key %q", k)
		}
	}
	switch {
	case c.Every == 0 && c.Spec == "":
		return Check{}, fmt.Errorf("%s needs every= or cron=", c.Name)
	case c.Every != 0 && c.Spec != "":
		return Check{}, fmt.Errorf("%s: use every= or cron=, not both", c.Name)
	case c.Every != 0 && tzSet:
		return Check{}, fmt.Errorf("%s: tz only applies with cron=", c.Name)
	}
	if c.Spec != "" {
		loc, err := time.LoadLocation(c.TZ)
		if err != nil {
			return Check{}, fmt.Errorf("tz %q: unknown time zone", c.TZ)
		}
		if c.Cron, err = ParseCron(c.Spec, loc); err != nil {
			return Check{}, fmt.Errorf("cron: %v", err)
		}
	}
	return c, nil
}
