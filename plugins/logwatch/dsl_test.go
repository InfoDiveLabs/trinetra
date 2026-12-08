package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseRuleOK(t *testing.T) {
	r, err := ParseRule(`web-errors container=web* match="ERROR|panic: .+" count=3 within=5m severity=critical`)
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "web-errors" || r.Container != "web*" || r.MatchSrc != "ERROR|panic: .+" || r.Count != 3 ||
		r.Within != 5*time.Minute || r.Severity != "critical" || !r.Re.MatchString("panic: boom") {
		t.Fatalf("rule = %+v", r)
	}
	r, err = ParseRule(`a container=db match=oom`)
	if err != nil || r.Count != 1 || r.Severity != "warning" || r.Within != 0 {
		t.Fatalf("defaults: %+v %v", r, err)
	}
	r, err = ParseRule(`q container=x match="say \"hi\""`)
	if err != nil || r.MatchSrc != `say "hi"` {
		t.Fatalf("escaped quote: %+v %v", r, err)
	}
	r, err = ParseRule(`d container=x match="\d+ failed"`)
	if err != nil || !r.Re.MatchString("12 failed") {
		t.Fatalf("regex escape: %+v %v", r, err)
	}
}

func TestParseRuleErrorColumns(t *testing.T) {
	bad := []struct {
		line string
		col  int
		msg  string
	}{
		{"", 1, "empty"},
		{"   ", 1, "empty"},
		{"container=a match=b", 1, "start with a name"},
		{"Web container=a match=b", 1, "lowercase"},
		{"_x container=a match=b", 1, "lowercase"},
		{"r junk", 3, "key=value"},
		{"r container=a match=b bogus=1", 23, "unknown option"},
		{"r container=a container=b match=x", 15, "set twice"},
		{"r container= match=x", 3, "must not be empty"},
		{"r container=[ match=x", 13, "valid glob"},
		{"r container=a match=x severity=fatal", 32, "warning or critical"},
		{"r container=a match=x count=0 within=1m", 29, "count must"},
		{"r container=a match=x count=abc within=1m", 29, "count must"},
		{"r container=a match=x count=2 within=0s", 38, "within must"},
		{"r container=a match=x count=2 within=48h", 38, "within must"},
		{"r container=a match=x count=2", 23, "count needs within"},
		{"r container=a match=x within=1m", 23, "within needs count"},
		{"r container=a", 14, "missing match"},
		{"r match=a", 10, "missing container"},
		{`r container=a match="open`, 15, "unterminated"},
		{`r container=a match=(abc`, 21, "invalid regex"},
		{`r container=a match="x(y"`, 22, "invalid regex"},
		{`r container=a match=a** `, 22, "invalid regex"},
		{"r container=a match=" + strings.Repeat("a", maxRegexLen+1), 21, "longer than"},
	}
	for _, b := range bad {
		_, err := ParseRule(b.line)
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("%q: error = %v, want *ParseError", b.line, err)
			continue
		}
		if pe.Col != b.col || !strings.Contains(pe.Msg, b.msg) {
			t.Errorf("%q: got col %d %q, want col %d containing %q", b.line, pe.Col, pe.Msg, b.col, b.msg)
		}
	}
}

func TestParseRuleGarbageNeverPanics(t *testing.T) {
	for _, s := range []string{"\x00\x01", "=", "==", `"`, `""`, "a b c d", "r container=a match=\xff\xfe", "\t\t", strings.Repeat("x=", 500)} {
		if _, err := ParseRule(s); err == nil && s != "" {
			t.Errorf("%q parsed without error", s)
		}
	}
}

func TestRegexIsRE2(t *testing.T) {
	if _, err := ParseRule(`r container=a match="(?=lookahead)x"`); err == nil {
		t.Fatal("lookahead is not RE2 and must be rejected")
	}
	if _, err := ParseRule(`r container=a match="(a+)+$"`); err != nil {
		t.Fatalf("catastrophic-in-backtrackers pattern is fine in RE2: %v", err)
	}
}
