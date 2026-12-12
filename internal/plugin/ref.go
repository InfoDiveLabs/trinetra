package plugin

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// HostToASCII turns a URL host into its ASCII form or refuses it. The default accepts only ASCII letters, digits, hyphens, underscores and dots, so the daemon needs no IDNA tables; the web server sets it to idna.Lookup.ToASCII to take unicode hosts.
var HostToASCII = asciiHost

func asciiHost(h string) (string, error) {
	h = strings.ToLower(h)
	for _, label := range strings.Split(strings.TrimSuffix(h, "."), ".") {
		if label == "" || len(label) > 63 {
			return "", errors.New("host has an empty or overlong label")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", errors.New("host is not an ASCII domain name; use punycode")
			}
		}
	}
	return h, nil
}

// LinkURLHost returns the punycode host a link widget URL opens, or an error unless it is an absolute https URL to a DNS name with no credentials, secrets, spaces or control characters.
func LinkURLHost(raw string) (string, error) {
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
	if host, err = HostToASCII(host); err != nil || host == "" {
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

// CheckRef accepts a link target a plugin may use for m: an https URL LinkURLHost accepts, or a trinetra: reference ParseRef accepts whose page, if any, m declares as a nav.page.
func CheckRef(ref string, m manifest.Manifest) error {
	if !strings.HasPrefix(ref, protocol.RefScheme) {
		_, err := LinkURLHost(ref)
		return err
	}
	r, err := protocol.ParseRef(ref)
	if err != nil {
		return err
	}
	if r.Kind == protocol.RefPage {
		if _, ok := m.SlotDecl(manifest.SlotNavPage, r.ID); !ok {
			return fmt.Errorf("page %s is not a declared nav.page", r.ID)
		}
	}
	return nil
}
