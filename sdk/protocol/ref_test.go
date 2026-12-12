package protocol

import (
	"sort"
	"strings"
	"testing"
)

func TestParseRef(t *testing.T) {
	ok := []struct {
		ref  string
		want Ref
	}{
		{"trinetra:settings", Ref{Kind: RefSettings}},
		{"trinetra:page/checks", Ref{Kind: RefPage, ID: "checks"}},
		{"trinetra:core/monitoring", Ref{Kind: RefCore, ID: "monitoring"}},
		{"trinetra:core/container?name=web 1", Ref{Kind: RefCore, ID: "container", Value: "web 1"}},
		{"trinetra:core/container?name=web+1", Ref{Kind: RefCore, ID: "container", Value: "web 1"}},
		{"trinetra:core/alert?key=a/b", Ref{Kind: RefCore, ID: "alert", Value: "a/b"}},
		{"trinetra:core/alert?key=a%26x%3D1", Ref{Kind: RefCore, ID: "alert", Value: "a&x=1"}},
		{"trinetra:core/error?id=ab12", Ref{Kind: RefCore, ID: "error", Value: "ab12"}},
		{"trinetra:core/notifications", Ref{Kind: RefCore, ID: "notifications"}},
		{"trinetra:page/checks?check=db1", Ref{Kind: RefPage, ID: "checks", Param: "check", Value: "db1"}},
		{"trinetra:page/checks?a_1=" + strings.Repeat("v", 128), Ref{Kind: RefPage, ID: "checks", Param: "a_1", Value: strings.Repeat("v", 128)}},
		{"trinetra:page/checks?check=a%20b%2Fc%26d", Ref{Kind: RefPage, ID: "checks", Param: "check", Value: "a b/c&d"}},
		{"trinetra:page/checks?" + strings.Repeat("k", 32) + "=1", Ref{Kind: RefPage, ID: "checks", Param: strings.Repeat("k", 32), Value: "1"}},
	}
	for _, c := range ok {
		got, err := ParseRef(c.ref)
		if err != nil || got != c.want {
			t.Errorf("%q: %+v %v", c.ref, got, err)
		}
	}
	bad := []string{
		"", "settings", "trinetra:", "trinetra:settings/x", "trinetra:settings?x=1", "trinetra:page/", "trinetra:page/Bad Id",
		"trinetra:page/a/b", "trinetra:core/users", "trinetra:core/", "trinetra:core/alert", "trinetra:core/alert?key=",
		"trinetra:core/alert?key=a&x=1", "trinetra:core/alert?key=a&key=b", "trinetra:core/alerts?key=a", "trinetra:core/container?id=web",
		"trinetra:core/alert?key=%zz", "trinetra:core/alert?key=a\nb", "trinetra:core/alert?key=a\x7fb", "trinetra:core/error?id=..",
		"trinetra:core/error?id=.", "trinetra:core/error?id=crash/x", "trinetra:core/error?id=%2Fx", "javascript:alert(1)", "https://example.com", "TRINETRA:settings",
		"trinetra:core/alert?key=" + strings.Repeat("a", MaxLinkURL),
		"trinetra:page/checks?", "trinetra:page/checks?check=", "trinetra:page/checks?check", "trinetra:page/checks?check=a&b=c",
		"trinetra:page/checks?check=a&check=b", "trinetra:page/checks?A=1", "trinetra:page/checks?1a=1", "trinetra:page/checks?_a=1",
		"trinetra:page/checks?" + strings.Repeat("k", 33) + "=1", "trinetra:page/checks?check=" + strings.Repeat("v", 129),
		"trinetra:page/checks?check=a%0ab", "trinetra:page/checks?check=a%7fb", "trinetra:page/checks?check=a\x01b",
		"trinetra:page/checks?check=a%e2%80%aeb", "trinetra:page/checks?check=a\u202eb", "trinetra:page/checks?check=a%c2%85b",
		"trinetra:page/checks?check=a#frag", "trinetra:page/checks#frag", "trinetra:page/checks?check=a%23b#x", "trinetra:page/checks?check=%zz",
		"trinetra:page/checks?check=a;b=c", "trinetra:page/checks?check=a&", "trinetra:page/checks?&check=a", "trinetra:page/checks?check=a&&", "trinetra:page/checks?check=%ff", "trinetra:settings?check=1",
	}
	for _, ref := range bad {
		if got, err := ParseRef(ref); err == nil {
			t.Errorf("%q accepted as %+v", ref, got)
		}
	}
}

func TestCoreRefsTakeAtMostOneKey(t *testing.T) {
	want := map[string]string{"monitoring": "", "container": "name", "alerts": "", "alert": "key", "errors": "", "error": "id",
		"host": "", "fleet": "", "history": "", "notifications": ""}
	names := CoreRefNames()
	if len(names) != len(want) || !sort.StringsAreSorted(names) {
		t.Fatalf("CoreRefNames = %v", names)
	}
	for k, v := range want {
		if got, ok := CoreRefKey(k); !ok || got != v {
			t.Errorf("CoreRefKey(%q) = %q, %v", k, got, ok)
		}
	}
	if _, ok := CoreRefKey("users"); ok {
		t.Error("users is linkable")
	}
	names[0] = "users"
	if _, ok := CoreRefKey("users"); ok || CoreRefNames()[0] == "users" {
		t.Error("CoreRefNames exposes the allow-list")
	}
}

func TestValidPageParam(t *testing.T) {
	if !ValidPageParam("check", "db1") || ValidPageParam("Check", "db1") || ValidPageParam("check", "") || ValidPageParam("check", "a\u202eb") {
		t.Error("ValidPageParam")
	}
}
