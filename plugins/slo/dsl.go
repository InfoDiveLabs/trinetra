package main

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	minWindow  = time.Hour
	maxWindow  = 90 * 24 * time.Hour
	maxNameLen = 32
)

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	metricPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,95}$`)
)

// Op is a comparison operator of a good-event definition.
type Op string

const (
	OpLT Op = "<"
	OpLE Op = "<="
	OpGT Op = ">"
	OpGE Op = ">="
	OpEQ Op = "=="
	OpNE Op = "!="
)

var goodOps = []Op{OpLE, OpGE, OpEQ, OpNE, OpLT, OpGT}

// Good is a parsed good-event definition such as "< 500".
type Good struct {
	Op    Op
	Value float64
}

// ParseGood parses "<op> <value>" with op one of < <= > >= == != (whitespace between them is optional).
func ParseGood(s string) (Good, error) {
	s = strings.TrimSpace(s)
	for _, op := range goodOps {
		if !strings.HasPrefix(s, string(op)) {
			continue
		}
		rest := strings.TrimSpace(s[len(op):])
		if rest == "" {
			return Good{}, fmt.Errorf("good %q has no value after %s", s, op)
		}
		v, err := strconv.ParseFloat(rest, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return Good{}, fmt.Errorf("good %q: %q is not a number", s, rest)
		}
		return Good{Op: op, Value: v}, nil
	}
	return Good{}, fmt.Errorf("good %q must start with one of < <= > >= == !=", s)
}

// Judge classifies a bucket by its min and max: good only when every sample in it is good.
func (g Good) Judge(min, max float64) bool {
	switch g.Op {
	case OpLT:
		return max < g.Value
	case OpLE:
		return max <= g.Value
	case OpGT:
		return min > g.Value
	case OpGE:
		return min >= g.Value
	case OpEQ:
		return min == g.Value && max == g.Value
	case OpNE:
		return g.Value < min || g.Value > max
	}
	return false
}

// Objective is one parsed objectives line.
type Objective struct {
	Name   string
	Series string
	// Check is the checks@1 check name for a series=checks:<name> target.
	Check  string
	Good   Good
	Target float64
	Window time.Duration
}

// Budget returns the allowed bad fraction, 1 - target/100.
func (o Objective) Budget() float64 { return 1 - o.Target/100 }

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

// ParseDuration accepts a whole number followed by m, h, d or w (for example 30d); time.ParseDuration forms also work.
func ParseDuration(s string) (time.Duration, error) {
	bad := fmt.Errorf("duration %q: use a whole number and a unit such as 30d", s)
	if len(s) < 2 {
		return 0, bad
	}
	unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[s[len(s)-1]]
	if unit != 0 {
		if n, err := strconv.ParseUint(s[:len(s)-1], 10, 32); err == nil {
			return time.Duration(n) * unit, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
	}
	return 0, bad
}

// ParseObjective parses: <name> series=<metric> good="<op> <value>" target=99.9 window=30d.
func ParseObjective(line string) (Objective, error) {
	toks, err := tokenize(line)
	if err != nil {
		return Objective{}, err
	}
	if len(toks) == 0 {
		return Objective{}, fmt.Errorf("col 1: empty objective")
	}
	var o Objective
	o.Name = toks[0].text
	if !namePattern.MatchString(o.Name) {
		return Objective{}, fmt.Errorf("col %d: name %q must be lowercase letters, digits, - or _ (up to %d)", toks[0].col, o.Name, maxNameLen)
	}
	seen := map[string]bool{}
	for _, t := range toks[1:] {
		k, v, ok := strings.Cut(t.text, "=")
		if !ok || k == "" {
			return Objective{}, fmt.Errorf("col %d: expected key=value, got %q", t.col, t.text)
		}
		if seen[k] {
			return Objective{}, fmt.Errorf("col %d: %s set twice", t.col, k)
		}
		seen[k] = true
		switch k {
		case "series":
			if strings.HasPrefix(v, checksPrefix) {
				name, err := parseChecksTarget(v)
				if err != nil {
					return Objective{}, fmt.Errorf("col %d: %v", t.col, err)
				}
				o.Series, o.Check = v, name
				continue
			}
			if !metricPattern.MatchString(v) {
				return Objective{}, fmt.Errorf("col %d: series %q is not a valid metric name", t.col, v)
			}
			o.Series = v
		case "good":
			if o.Good, err = ParseGood(v); err != nil {
				return Objective{}, fmt.Errorf("col %d: %v", t.col, err)
			}
		case "target":
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(f) || f <= 0 || f >= 100 {
				return Objective{}, fmt.Errorf("col %d: target %q must be a percentage above 0 and below 100", t.col, v)
			}
			o.Target = f
		case "window":
			d, err := ParseDuration(v)
			if err != nil {
				return Objective{}, fmt.Errorf("col %d: %v", t.col, err)
			}
			if d < minWindow || d > maxWindow {
				return Objective{}, fmt.Errorf("col %d: window %q must be between 1h and 90d", t.col, v)
			}
			o.Window = d
		default:
			return Objective{}, fmt.Errorf("col %d: unknown key %q (use series, good, target, window)", t.col, k)
		}
	}
	if o.Check != "" {
		if seen["good"] {
			return Objective{}, fmt.Errorf("good is fixed to == 1 for %s targets", checksPrefix)
		}
		o.Good = Good{Op: OpEQ, Value: 1}
		seen["good"] = true
	}
	for _, need := range []string{"series", "good", "target", "window"} {
		if !seen[need] {
			return Objective{}, fmt.Errorf("missing %s=", need)
		}
	}
	return o, nil
}
