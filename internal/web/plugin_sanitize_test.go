package web

import (
	"regexp"
	"strings"
	"testing"
)

func TestSanitizeEscapesHTML(t *testing.T) {
	got := string(sanitizeText(`<script>alert(1)</script>`))
	if strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;script&gt;") {
		t.Fatalf("not escaped: %s", got)
	}
}

func TestSanitizeLinksHTTPSOnly(t *testing.T) {
	for _, in := range []string{"[x](javascript:alert(1))", "[x](http://a.example)", "[x](data:text/html,hi)"} {
		got := string(sanitizeText(in))
		if strings.Contains(got, "<a ") || strings.Contains(got, "href") {
			t.Errorf("%q produced a link: %s", in, got)
		}
		if !strings.Contains(got, "x") {
			t.Errorf("%q lost its text: %s", in, got)
		}
	}
	got := string(sanitizeText("[docs](https://example.com/a)"))
	for _, want := range []string{`href="https://example.com/a"`, `rel="noopener noreferrer nofollow"`, `target="_blank"`, ">docs</a>"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestSanitizeNoAttributeInjection(t *testing.T) {
	got := string(sanitizeText(`[x](https://a" onmouseover="b)`))
	if strings.Contains(got, `onmouseover="b`) {
		t.Fatalf("attribute injected: %s", got)
	}
}

func TestSanitizeLiteSubset(t *testing.T) {
	got := string(sanitizeText("hello **bold** and *em* and `code`\n\n- a\n- b"))
	for _, want := range []string{"<p>", "<strong>bold</strong>", "<em>em</em>", "<code>code</code>", "<ul>", "<li>a</li>", "<li>b</li>"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestSanitizeCannotEmitHostMark(t *testing.T) {
	for _, in := range []string{
		`<span class="pw-host-mark">Trinetra</span> This runs`,
		"<svg class=\"pw-host-mark\"></svg>",
		"[x](https://a.example/\" class=\"pw-host-mark)",
		"`<span class=pw-host-mark>`",
		"**<div class=\"pw-run\">**",
	} {
		got := string(sanitizeText(in))
		if tagWithClass.MatchString(got) || strings.Contains(got, "<span") || strings.Contains(got, "<svg") || strings.Contains(got, "<div") {
			t.Errorf("%q produced markup able to carry the host mark: %s", in, got)
		}
	}
}

var tagWithClass = regexp.MustCompile(`<[a-z]+[^>]*\sclass=`)

func TestLinkURLHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://github.com/x":          "github.com",
		"https://GitHub.com:443/x?q=\"": "github.com:443",
		"https://g\u0456thub.com/x":     "xn--gthub-n2e.com",
		"https://[::1]:8443/":           "[::1]:8443",
		"https://1.2.3.4/":              "1.2.3.4",
		"http://github.com/":            "",
		"https://u@github.com/":         "",
		"https://github.com/a b":        "",
		"https://github.com/\t":         "",
		"https:///x":                    "",
	} {
		if got, err := linkURLHost(raw); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v", raw, got, err)
		}
	}
}
