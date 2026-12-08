package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxSlugLen = 48

const currencySymbols = "$€£¥₹₽₩₺₪฿₫₱₴₦"

// Cost is a recurring price; Currency is a three-letter code (upper-cased) or a single symbol, kept as written and never converted.
type Cost struct {
	Amount   float64
	Currency string
	Per      string
}

// Monthly returns the cost per month.
func (c Cost) Monthly() float64 {
	if c.Per == "year" {
		return c.Amount / 12
	}
	return c.Amount
}

func (c Cost) String() string { return fmt.Sprintf("%.2f %s/%s", c.Amount, c.Currency, c.Per) }

// Item is one parsed items line.
type Item struct {
	Name     string
	Slug     string
	Cost     *Cost
	Renews   time.Time
	Provider string
	Note     string
}

// HasRenewal reports whether a renewal date is set.
func (it Item) HasRenewal() bool { return !it.Renews.IsZero() }

type token struct {
	text string
	col  int
}

func tokenize(line string) ([]token, error) {
	var out []token
	i := 0
	for i < len(line) {
		if line[i] == ' ' || line[i] == '\t' {
			i++
			continue
		}
		start := i
		var b strings.Builder
		quoted := false
		for i < len(line) {
			c := line[i]
			if c == '"' {
				quoted = !quoted
				i++
				continue
			}
			if !quoted && (c == ' ' || c == '\t') {
				break
			}
			b.WriteByte(c)
			i++
		}
		if quoted {
			return nil, fmt.Errorf("col %d: unterminated quote", start+1)
		}
		out = append(out, token{text: b.String(), col: start + 1})
	}
	return out, nil
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	n := strings.Trim(b.String(), "-")
	if len(n) > maxSlugLen {
		n = strings.Trim(n[:maxSlugLen], "-")
	}
	return n
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func skipSpace(s string) string { return strings.TrimLeft(s, " \t") }

func currencyPrefix(s string) (cur, rest string) {
	if r, n := utf8.DecodeRuneInString(s); n > 0 && strings.ContainsRune(currencySymbols, r) {
		return string(r), s[n:]
	}
	i := 0
	for i < len(s) && isLetter(s[i]) {
		i++
	}
	if i == 0 {
		return "", s
	}
	return strings.ToUpper(s[:i]), s[i:]
}

// ParseCost parses <number><currency>/<month|year>, with the currency before or after the number:
// 12.50EUR/month, EUR12.50/month, $5/month, 120 SEK/year. The currency is a three-letter code or one symbol.
func ParseCost(s string) (Cost, error) {
	s = strings.TrimSpace(s)
	slash := strings.LastIndexByte(s, '/')
	if slash < 0 {
		return Cost{}, fmt.Errorf("cost %q needs /month or /year", s)
	}
	per := s[slash+1:]
	if per != "month" && per != "year" {
		return Cost{}, fmt.Errorf("cost %q: period must be month or year", s)
	}
	rest := skipSpace(s[:slash])
	pre, rest := currencyPrefix(rest)
	rest = skipSpace(rest)
	i := 0
	for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
		i++
	}
	if i == 0 {
		return Cost{}, fmt.Errorf("cost %q needs an amount such as 12.50EUR/month", s)
	}
	amount, err := strconv.ParseFloat(rest[:i], 64)
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return Cost{}, fmt.Errorf("cost %q: %q is not an amount", s, rest[:i])
	}
	post, tail := currencyPrefix(skipSpace(rest[i:]))
	if strings.TrimSpace(tail) != "" {
		return Cost{}, fmt.Errorf("cost %q: unexpected %q after the amount", s, strings.TrimSpace(tail))
	}
	cur := pre + post
	switch {
	case pre != "" && post != "":
		return Cost{}, fmt.Errorf("cost %q has a currency on both sides of the amount", s)
	case cur == "":
		return Cost{}, fmt.Errorf("cost %q needs a currency such as EUR or $", s)
	case isLetter(cur[0]) && len(cur) != 3:
		return Cost{}, fmt.Errorf("cost %q: currency %q must be a three-letter code or one symbol", s, cur)
	}
	return Cost{Amount: amount, Currency: cur, Per: per}, nil
}

// ParseItem parses: <node-or-name> [cost=<n><cur>/<month|year>] [renews=YYYY-MM-DD] [provider="..."] [note="..."].
func ParseItem(line string) (Item, error) {
	toks, err := tokenize(line)
	if err != nil {
		return Item{}, err
	}
	if len(toks) == 0 {
		return Item{}, fmt.Errorf("col 1: empty item")
	}
	it := Item{Name: toks[0].text, Slug: slugify(toks[0].text)}
	if it.Slug == "" || strings.Contains(it.Name, "=") {
		return Item{}, fmt.Errorf("col %d: name %q must start with a node or asset name, and contain a letter or digit", toks[0].col, it.Name)
	}
	seen := map[string]bool{}
	for _, t := range toks[1:] {
		k, v, ok := strings.Cut(t.text, "=")
		if !ok || k == "" {
			return Item{}, fmt.Errorf("col %d: expected key=value, got %q", t.col, t.text)
		}
		if seen[k] {
			return Item{}, fmt.Errorf("col %d: %s set twice", t.col, k)
		}
		seen[k] = true
		switch k {
		case "cost":
			c, err := ParseCost(v)
			if err != nil {
				return Item{}, fmt.Errorf("col %d: %v", t.col, err)
			}
			it.Cost = &c
		case "renews":
			d, err := time.Parse("2006-01-02", v)
			if err != nil {
				return Item{}, fmt.Errorf("col %d: renews %q must be a date as YYYY-MM-DD", t.col, v)
			}
			it.Renews = d
		case "provider":
			it.Provider = v
		case "note":
			it.Note = v
		default:
			return Item{}, fmt.Errorf("col %d: unknown key %q (use cost, renews, provider, note)", t.col, k)
		}
	}
	return it, nil
}

// DaysUntil is the number of calendar days from now's UTC date to date; negative when past.
func DaysUntil(date, now time.Time) int {
	n := now.UTC()
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	d := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
	return int(d.Sub(today) / (24 * time.Hour))
}

// Total is the monthly cost of all items in one currency.
type Total struct {
	Currency string
	Monthly  float64
}

// Totals sums monthly costs per currency, sorted by currency. Currencies are never converted or merged.
func Totals(items []Item) []Total {
	sum := map[string]float64{}
	for _, it := range items {
		if it.Cost != nil {
			sum[it.Cost.Currency] += it.Cost.Monthly()
		}
	}
	out := make([]Total, 0, len(sum))
	for c, v := range sum {
		out = append(out, Total{Currency: c, Monthly: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}
