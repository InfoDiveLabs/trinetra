package errlog

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestErrIDStable(t *testing.T) {
	id := ErrID("fleet", "child %s rejected: %v", "f.run")
	if id != ErrID("fleet", "child %s rejected: %v", "f.run") {
		t.Fatal("ErrID not stable")
	}
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("ErrID %q is not 12 lowercase hex", id)
	}
	for _, other := range []string{
		ErrID("web", "child %s rejected: %v", "f.run"),
		ErrID("fleet", "child %s refused: %v", "f.run"),
		ErrID("fleet", "child %s rejected: %v", "f.stop"),
		ErrID("fleet", "child %s rejected: %v", ""),
	} {
		if other == id {
			t.Fatalf("ErrID did not change: %s", other)
		}
	}
}

func TestTemplate(t *testing.T) {
	for in, want := range map[string]string{
		"exit 137 after 5012ms pid 4411": "exit 0 after 0ms pid 0",
		"token deadbeefcafe0011 bad":     "token x bad",
		"id DEADBEEF ok":                 "id x ok",
		"no digits":                      "no digits",
	} {
		if got := Template(in); got != want {
			t.Errorf("Template(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanCaps(t *testing.T) {
	fields := map[string]string{}
	for i := 0; i < 30; i++ {
		fields[fmt.Sprintf("k%02d", i)] = "v"
	}
	long := strings.Repeat("a", 2000) + strings.Repeat("b", 4096)
	fields["k00"] = long
	fields[strings.Repeat("K", 100)] = "x"
	r := Clean(Record{
		Level:  "debug",
		Msg:    strings.Repeat("é", 2500) + "\x1b[31mred\x00",
		Stack:  strings.Repeat("s", 20<<10),
		Fields: fields,
	})
	if len(r.Msg) != MaxMsg || !utf8.ValidString(r.Msg) {
		t.Fatalf("msg is %d bytes, valid %v", len(r.Msg), utf8.ValidString(r.Msg))
	}
	if len(r.Stack) != MaxStack {
		t.Fatalf("stack is %d bytes", len(r.Stack))
	}
	if len(r.Fields) != MaxFields {
		t.Fatalf("%d fields", len(r.Fields))
	}
	if _, ok := r.Fields[strings.Repeat("K", MaxFieldKey)]; !ok {
		t.Fatalf("long key not cut to %d bytes: %v", MaxFieldKey, r.Fields)
	}
	if _, ok := r.Fields["k29"]; ok {
		t.Fatal("fields beyond the cap are not dropped in key order")
	}
	if v := r.Fields["k00"]; v != long[len(long)-MaxFieldValue:] {
		t.Fatalf("value kept %d bytes, not the last %d", len(v), MaxFieldValue)
	}
	if r.Level != LevelWarn {
		t.Fatalf("level %q", r.Level)
	}
	if Clean(Record{Level: "ERROR"}).Level != LevelError {
		t.Fatal("ERROR not kept")
	}

	r = Clean(Record{Msg: "a\x1b[31mb\x00c\r\n\td\u0085", Component: "x\x07y"})
	if strings.ContainsAny(r.Msg, "\x1b\x00\r\u0085") || r.Msg != "a[31mbc\n\td" {
		t.Fatalf("control characters kept: %q", r.Msg)
	}
	if r := Clean(Record{Msg: "ab\u202edc\u2066e\u200bf"}); r.Msg != "abdcef" {
		t.Fatalf("format characters kept: %q", r.Msg)
	}
	if r.Component != "xy" {
		t.Fatalf("component %q", r.Component)
	}
	if r := Clean(Record{Msg: "bad \xff byte"}); !utf8.ValidString(r.Msg) {
		t.Fatalf("invalid UTF-8 kept: %q", r.Msg)
	}
	tail := Clean(Record{Fields: map[string]string{"k": "x" + strings.Repeat("é", 2048)}}).Fields["k"]
	if !utf8.ValidString(tail) || len(tail) > MaxFieldValue {
		t.Fatalf("value tail %d bytes, valid %v", len(tail), utf8.ValidString(tail))
	}
}

func TestDir(t *testing.T) {
	if got := Dir("/var/lib/trinetra"); got != "/var/lib/trinetra/errors" {
		t.Fatal(got)
	}
}

func TestFilesAndSanitize(t *testing.T) {
	got := Files("/d")
	want := []string{"/d/journal.jsonl", "/d/journal.jsonl.1", "/d/journal.jsonl.2", "/d/journal.jsonl.3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%q", got)
	}
	if s := Sanitize("a\x1b[1m‮\r\n\tb\xff"); s != "a[1m\n\tb�" {
		t.Fatalf("%q", s)
	}
}
