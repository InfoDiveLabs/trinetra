package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseCheck(t *testing.T) {
	c, err := ParseCheck("db-backup every=24h grace=30m")
	if err != nil || c.Name != "db-backup" || c.Every != 24*time.Hour || c.Grace != 30*time.Minute || c.Cron != nil {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = ParseCheck(`nightly cron="30 2 * * *" tz=Europe/Berlin grace=10m`)
	if err != nil || c.Cron == nil || c.TZ != "Europe/Berlin" || c.Grace != 10*time.Minute {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = ParseCheck("hourly cron=@hourly")
	if err != nil || c.Cron == nil || c.TZ != "UTC" || c.Grace != defaultGrace {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestParseCheckErrors(t *testing.T) {
	bad := map[string]string{
		"":                                    "empty",
		"   ":                                 "empty",
		"x":                                   "every= or cron=",
		"UPPER every=1h":                      "name",
		"-x every=1h":                         "name",
		strings.Repeat("a", 65) + " every=1h": "name",
		"a every=1h cron=@daily":              "not both",
		"a every=5s":                          "at least",
		"a every=soon":                        "every",
		"a every=1h grace=-1m":                "grace",
		"a every=1h grace=x":                  "grace",
		"a every=1h tz=UTC":                   "tz",
		"a cron=@daily tz=Mars/Base":          "tz",
		`a cron="1 2 3"`:                      "cron",
		`a cron="60 * * * *"`:                 "cron",
		"a every=1h bogus=1":                  "unknown",
		`a cron="* * * * *`:                   "quote",
		"a every":                             "key=value",
		"a every=1h every=2h":                 "twice",
		"\x00 every=1h":                       "name",
	}
	for line, want := range bad {
		_, err := ParseCheck(line)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseCheck(%q) = %v, want error containing %q", line, err, want)
		}
	}
}

func TestToken(t *testing.T) {
	a, b := Token("secret-secret-secret", "x"), Token("secret-secret-secret", "y")
	if len(a) != 24 || a == b || a != Token("secret-secret-secret", "x") || a == Token("other-other-other-1", "x") {
		t.Fatalf("a=%q b=%q", a, b)
	}
	for _, r := range a {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("token %q not hex", a)
		}
	}
}

func TestDue(t *testing.T) {
	c, _ := ParseCheck("a every=1h")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if got := c.Due(base); !got.Equal(base.Add(time.Hour)) {
		t.Fatalf("every due %s", got)
	}
	c, _ = ParseCheck(`a cron="0 3 * * *" tz=Asia/Kolkata`)
	loc, _ := time.LoadLocation("Asia/Kolkata")
	if got, want := c.Due(base), time.Date(2026, 1, 2, 3, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("cron due %s want %s", got, want)
	}
}
