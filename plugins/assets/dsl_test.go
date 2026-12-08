package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseCost(t *testing.T) {
	for in, want := range map[string]Cost{
		"12.50EUR/month": {12.5, "EUR", "month"},
		"EUR12.5/month":  {12.5, "EUR", "month"},
		"usd 5/month":    {5, "USD", "month"},
		"$5/month":       {5, "$", "month"},
		"5$/month":       {5, "$", "month"},
		"€120/year":      {120, "€", "year"},
		"120 SEK/year":   {120, "SEK", "year"},
		"₹499/month":     {499, "₹", "month"},
		"0EUR/month":     {0, "EUR", "month"},
	} {
		got, err := ParseCost(in)
		if err != nil || got != want {
			t.Errorf("ParseCost(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "/", "5/month", "EUR/month", "EUR5", "EUR5/week", "EUR5/", "$EUR5/month", "$5EUR/month", "EURO5/month",
		"-5EUR/month", "NaNEUR/month", "1e400EUR/month", "5,0EUR/month", "EUR5/month/year", "\x00\xff", "EUR5 EUR/month"} {
		if _, err := ParseCost(in); err == nil {
			t.Errorf("ParseCost(%q) accepted", in)
		}
	}
}

func TestMonthly(t *testing.T) {
	if got := (Cost{120, "EUR", "year"}).Monthly(); got != 10 {
		t.Errorf("yearly 120 = %v per month", got)
	}
	if got := (Cost{7, "EUR", "month"}).Monthly(); got != 7 {
		t.Errorf("monthly 7 = %v", got)
	}
}

func TestParseItem(t *testing.T) {
	it, err := ParseItem(`web-1 cost=12.50EUR/month renews=2027-03-01 provider="Hetzner Cloud" note="primary, eu-central"`)
	if err != nil {
		t.Fatal(err)
	}
	want := Item{Name: "web-1", Slug: "web-1", Cost: &Cost{12.5, "EUR", "month"}, Renews: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Provider: "Hetzner Cloud", Note: "primary, eu-central"}
	if it.Name != want.Name || it.Slug != want.Slug || *it.Cost != *want.Cost || !it.Renews.Equal(want.Renews) || it.Provider != want.Provider || it.Note != want.Note {
		t.Fatalf("item = %+v", it)
	}
	it, err = ParseItem(`"Office NAS.local"`)
	if err != nil || it.Name != "Office NAS.local" || it.Slug != "office-nas-local" || it.Cost != nil || !it.Renews.IsZero() {
		t.Fatalf("bare item = %+v, %v", it, err)
	}
}

func TestParseItemErrors(t *testing.T) {
	for in, want := range map[string]string{
		"":                                    "empty",
		"  ":                                  "empty",
		"web cost=oops":                       "cost",
		"web cost=5EUR/month cost=6EUR/month": "set twice",
		"web renews=2027-13-01":               "renews",
		"web renews=tomorrow":                 "renews",
		"web renews=2027-3-1":                 "renews",
		`web note="open`:                      "unterminated",
		"web colour=red":                      "unknown key",
		"web stray":                           "key=value",
		"---":                                 "name",
		"\x00\xff":                            "",
	} {
		_, err := ParseItem(in)
		if err == nil {
			t.Errorf("%q accepted", in)
		} else if !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %q lacks %q", in, err, want)
		}
	}
}

func TestDaysUntil(t *testing.T) {
	now := time.Date(2026, 12, 8, 23, 59, 0, 0, time.UTC)
	for _, c := range []struct {
		date string
		want int
	}{{"2026-12-08", 0}, {"2026-12-09", 1}, {"2026-12-07", -1}, {"2027-01-01", 24}} {
		d, _ := time.Parse("2006-01-02", c.date)
		if got := DaysUntil(d, now); got != c.want {
			t.Errorf("DaysUntil(%s) = %d, want %d", c.date, got, c.want)
		}
	}
}

func TestTotalsKeepCurrenciesApart(t *testing.T) {
	items := []Item{
		{Cost: &Cost{10, "EUR", "month"}}, {Cost: &Cost{120, "EUR", "year"}},
		{Cost: &Cost{5, "USD", "month"}}, {Cost: &Cost{5, "$", "month"}}, {},
	}
	got := Totals(items)
	if len(got) != 3 {
		t.Fatalf("totals = %+v", got)
	}
	want := map[string]float64{"EUR": 20, "USD": 5, "$": 5}
	for _, tot := range got {
		if want[tot.Currency] != tot.Monthly {
			t.Errorf("%s = %v", tot.Currency, tot.Monthly)
		}
	}
	if got[0].Currency != "$" || got[1].Currency != "EUR" || got[2].Currency != "USD" {
		t.Errorf("order = %+v", got)
	}
}
