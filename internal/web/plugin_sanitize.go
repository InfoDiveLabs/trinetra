package web

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"net"
	"net/url"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
	"golang.org/x/net/idna"
)

// sanitizeText renders the "lite" subset: paragraphs, **bold**, *em*, `code`, "- " lists and https links; everything else is escaped.
func sanitizeText(s string) template.HTML {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	for _, block := range strings.Split(s, "\n\n") {
		lines := strings.Split(strings.Trim(block, "\n"), "\n")
		if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
			continue
		}
		if allListItems(lines) {
			b.WriteString("<ul>")
			for _, l := range lines {
				b.WriteString("<li>" + liteInline(strings.TrimPrefix(l, "- ")) + "</li>")
			}
			b.WriteString("</ul>")
			continue
		}
		parts := make([]string, len(lines))
		for i, l := range lines {
			parts[i] = liteInline(l)
		}
		b.WriteString("<p>" + strings.Join(parts, "<br>") + "</p>")
	}
	return template.HTML(b.String())
}

func allListItems(lines []string) bool {
	for _, l := range lines {
		if !strings.HasPrefix(l, "- ") {
			return false
		}
	}
	return len(lines) > 0
}

func liteInline(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case rest[0] == '`':
			if j := strings.IndexByte(rest[1:], '`'); j >= 0 {
				b.WriteString("<code>" + html.EscapeString(rest[1:1+j]) + "</code>")
				i += j + 2
				continue
			}
		case strings.HasPrefix(rest, "**"):
			if j := strings.Index(rest[2:], "**"); j > 0 {
				b.WriteString("<strong>" + html.EscapeString(rest[2:2+j]) + "</strong>")
				i += j + 4
				continue
			}
		case rest[0] == '*':
			if j := strings.IndexByte(rest[1:], '*'); j > 0 {
				b.WriteString("<em>" + html.EscapeString(rest[1:1+j]) + "</em>")
				i += j + 2
				continue
			}
		case rest[0] == '[':
			if label, href, n, ok := parseLink(rest); ok {
				if safeHTTPS(href) {
					b.WriteString(`<a href="` + html.EscapeString(href) + `" rel="noopener noreferrer nofollow" target="_blank">` + html.EscapeString(label) + `</a>`)
				} else {
					b.WriteString(html.EscapeString(label))
				}
				i += n
				continue
			}
		}
		b.WriteString(html.EscapeString(rest[:1]))
		i++
	}
	return b.String()
}

func parseLink(s string) (label, href string, n int, ok bool) {
	close := strings.Index(s, "](")
	if close < 0 {
		return
	}
	end := strings.IndexByte(s[close+2:], ')')
	if end < 0 {
		return
	}
	return s[1:close], s[close+2 : close+2+end], close + 2 + end + 1, true
}

func safeHTTPS(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\n\"'<>\\`") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// linkURLHost returns the punycode host a link widget URL opens, or an error unless it is an absolute https URL to a DNS name with no credentials, secrets, spaces or control characters.
func linkURLHost(raw string) (string, error) {
	if len(raw) > protocol.MaxLinkURL {
		return "", fmt.Errorf("url exceeds %d bytes", protocol.MaxLinkURL)
	}
	if !strings.HasPrefix(raw, "https://") {
		return "", errors.New("url is not https")
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c <= ' ' || c == 0x7f || c == '\\' {
			return "", errors.New("url has a space, backslash or control character")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("url is not an absolute https url")
	}
	if u.User != nil {
		return "", errors.New("url has credentials")
	}
	host := u.Hostname()
	if strings.Contains(host, ":") || net.ParseIP(host) != nil {
		return "", errors.New("url host is an ip address")
	}
	if host, err = idna.Lookup.ToASCII(host); err != nil || host == "" {
		return "", errors.New("url host is not a valid domain name")
	}
	if len(host) > 253 {
		return "", errors.New("url host exceeds 253 bytes")
	}
	if numericLabel(host) {
		return "", errors.New("url host is an ip address")
	}
	if carriesSecret(raw) {
		return "", errors.New("url carries a secret")
	}
	if p := u.Port(); p != "" {
		return net.JoinHostPort(host, p), nil
	}
	return host, nil
}

func numericLabel(host string) bool {
	host = strings.TrimSuffix(host, ".")
	last := host[strings.LastIndexByte(host, '.')+1:]
	if h, ok := strings.CutPrefix(strings.ToLower(last), "0x"); ok {
		return strings.Trim(h, "0123456789abcdef") == ""
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

func carriesSecret(raw string) bool {
	if errlog.RedactSecrets(raw) != raw {
		return true
	}
	dec, err := url.QueryUnescape(raw)
	return err == nil && errlog.RedactSecrets(dec) != dec
}

// unsafeRune reports C1 controls and the bidi controls that can reorder displayed text.
func unsafeRune(r rune) bool {
	return r >= 0x80 && r <= 0x9f || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}
