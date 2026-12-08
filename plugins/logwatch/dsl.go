package main

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"time"
)

const (
	maxRuleName  = 32
	maxRegexLen  = 1000
	maxRuleCount = 1000
	minWithin    = time.Second
	maxWithin    = 24 * time.Hour
)

// Rule is one parsed rule line. Count is 1 when the rule fires on any match.
type Rule struct {
	Name      string
	Container string
	MatchSrc  string
	Re        *regexp.Regexp
	Count     int
	Within    time.Duration
	Severity  string
}

func (r Rule) spec() string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s", r.Container, r.MatchSrc, r.Count, r.Within, r.Severity)
}

// ParseError locates a DSL problem by 1-based column.
type ParseError struct {
	Col int
	Msg string
}

func (e *ParseError) Error() string { return fmt.Sprintf("col %d: %s", e.Col, e.Msg) }

type token struct {
	text string
	raw  string
	col  int
}

// valueCol is the 1-based column where the value of a key=value token starts.
func (t token) valueCol() int {
	i := strings.IndexByte(t.raw, '=')
	if i < 0 {
		return t.col
	}
	c := t.col + i + 1
	if i+1 < len(t.raw) && t.raw[i+1] == '"' {
		c++
	}
	return c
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
			if quoted && c == '\\' && i+1 < len(line) && line[i+1] == '"' {
				b.WriteByte('"')
				i += 2
				continue
			}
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
			return nil, &ParseError{Col: start + 1, Msg: "unterminated quote"}
		}
		out = append(out, token{text: b.String(), raw: line[start:i], col: start + 1})
	}
	return out, nil
}

func validName(s string) bool {
	if s == "" || len(s) > maxRuleName {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '-' || r == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// ParseRule parses one line:
// <name> container=<glob> match="<regex>" [count=N within=<dur>] [severity=warning|critical].
func ParseRule(line string) (Rule, error) {
	toks, err := tokenize(line)
	if err != nil {
		return Rule{}, err
	}
	if len(toks) == 0 {
		return Rule{}, &ParseError{Col: 1, Msg: "empty rule"}
	}
	r := Rule{Name: toks[0].text, Count: 1, Severity: "warning"}
	if strings.Contains(r.Name, "=") {
		return Rule{}, &ParseError{Col: toks[0].col, Msg: "rule must start with a name, then key=value options"}
	}
	if !validName(r.Name) {
		return Rule{}, &ParseError{Col: toks[0].col, Msg: fmt.Sprintf("rule name must be 1-%d lowercase letters, digits, - or _, starting with a letter or digit", maxRuleName)}
	}
	seen := map[string]bool{}
	var countTok, withinTok token
	for _, t := range toks[1:] {
		eq := strings.IndexByte(t.text, '=')
		if eq < 0 {
			return Rule{}, &ParseError{Col: t.col, Msg: fmt.Sprintf("%q is not key=value", t.text)}
		}
		key, val := t.text[:eq], t.text[eq+1:]
		bad := func(col int, format string, a ...any) error {
			return &ParseError{Col: col, Msg: fmt.Sprintf(format, a...)}
		}
		if val == "" {
			return Rule{}, bad(t.col, "%s must not be empty", key)
		}
		if seen[key] {
			return Rule{}, bad(t.col, "%s is set twice", key)
		}
		seen[key] = true
		switch key {
		case "container":
			if _, err := path.Match(val, ""); err != nil {
				return Rule{}, bad(t.valueCol(), "container is not a valid glob")
			}
			r.Container = val
		case "match":
			if len(val) > maxRegexLen {
				return Rule{}, bad(t.valueCol(), "match is longer than %d characters", maxRegexLen)
			}
			re, err := regexp.Compile(val)
			if err != nil {
				col := t.valueCol()
				var se *syntax.Error
				if errors.As(err, &se) {
					if j := strings.Index(val, se.Expr); se.Expr != "" && j >= 0 {
						col += j
					}
					return Rule{}, bad(col, "invalid regex: %s", se.Code)
				}
				return Rule{}, bad(col, "invalid regex: %v", err)
			}
			r.MatchSrc, r.Re = val, re
		case "count":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > maxRuleCount {
				return Rule{}, bad(t.valueCol(), "count must be a whole number from 1 to %d", maxRuleCount)
			}
			r.Count, countTok = n, t
		case "within":
			d, err := time.ParseDuration(val)
			if err != nil || d < minWithin || d > maxWithin {
				return Rule{}, bad(t.valueCol(), "within must be a duration from %s to %s, such as 5m", minWithin, maxWithin)
			}
			r.Within, withinTok = d, t
		case "severity":
			if val != "warning" && val != "critical" {
				return Rule{}, bad(t.valueCol(), "severity must be warning or critical")
			}
			r.Severity = val
		default:
			return Rule{}, bad(t.col, "unknown option %q", key)
		}
	}
	last := toks[len(toks)-1]
	endCol := last.col + len(last.raw)
	switch {
	case !seen["container"]:
		return Rule{}, &ParseError{Col: endCol, Msg: "missing container="}
	case !seen["match"]:
		return Rule{}, &ParseError{Col: endCol, Msg: "missing match="}
	case seen["count"] && !seen["within"]:
		return Rule{}, &ParseError{Col: countTok.col, Msg: "count needs within="}
	case seen["within"] && !seen["count"]:
		return Rule{}, &ParseError{Col: withinTok.col, Msg: "within needs count="}
	}
	return r, nil
}
