package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseCheckDSL(t *testing.T) {
	ok := []struct {
		line string
		want Check
	}{
		{"http https://example.com/health", Check{Name: "https-example-com-health", Kind: KindHTTP, Target: "https://example.com/health"}},
		{"http http://x.test name=site interval=30s timeout=5s keyword=\"all good\" expect=204",
			Check{Name: "site", Kind: KindHTTP, Target: "http://x.test", Interval: 30 * time.Second, Timeout: 5 * time.Second, Keyword: "all good", Expect: 204}},
		{"tcp db.internal:5432", Check{Name: "db-internal-5432", Kind: KindTCP, Target: "db.internal:5432"}},
		{"tls example.com", Check{Name: "example-com-443", Kind: KindTLS, Target: "example.com:443"}},
		{"tls example.com:8443 name=Cert_A", Check{Name: "cert_a", Kind: KindTLS, Target: "example.com:8443"}},
		{"dns example.com record=TXT value=hello", Check{Name: "example-com", Kind: KindDNS, Target: "example.com", Record: "TXT", Value: "hello"}},
		{"dns example.com", Check{Name: "example-com", Kind: KindDNS, Target: "example.com", Record: "A"}},
		{"domain Example.COM", Check{Name: "example-com", Kind: KindDomain, Target: "example.com"}},
		{"domain example.org name=reg", Check{Name: "reg", Kind: KindDomain, Target: "example.org"}},
		{"smtp mail.example.com", Check{Name: "mail-example-com-25", Kind: KindSMTP, Target: "mail.example.com:25", StartTLS: "auto"}},
		{"smtp mail.example.com:587 starttls=require", Check{Name: "mail-example-com-587", Kind: KindSMTP, Target: "mail.example.com:587", StartTLS: "require"}},
		{"smtp mail.example.com:465", Check{Name: "mail-example-com-465", Kind: KindSMTP, Target: "mail.example.com:465", Implicit: true}},
		{"imap mx.example.com", Check{Name: "mx-example-com-143", Kind: KindIMAP, Target: "mx.example.com:143", StartTLS: "auto"}},
		{"imap mx.example.com:143 starttls=off name=i", Check{Name: "i", Kind: KindIMAP, Target: "mx.example.com:143", StartTLS: "off"}},
		{"imap mx.example.com:993", Check{Name: "mx-example-com-993", Kind: KindIMAP, Target: "mx.example.com:993", Implicit: true}},
	}
	for _, c := range ok {
		got, err := ParseCheck(c.line)
		if err != nil {
			t.Errorf("%q: %v", c.line, err)
			continue
		}
		if got != c.want {
			t.Errorf("%q:\n got %+v\nwant %+v", c.line, got, c.want)
		}
	}

	bad := []struct {
		line string
		col  int
		msg  string
	}{
		{"", 1, "empty"},
		{"ping example.com", 1, "unknown kind"},
		{"http", 5, "target"},
		{"http ftp://x.test", 6, "http or https"},
		{"tcp example.com", 5, "host:port"},
		{"tcp a:99999", 5, "port"},
		{"http https://x.test interval=5s", 21, "at least 10s"},
		{"http https://x.test timeout=2m", 21, "at most 1m"},
		{"http https://x.test bogus=1", 21, "unknown option"},
		{"http https://x.test expect=99", 21, "expect"},
		{"tcp a:1 keyword=x", 9, "only applies to http"},
		{"http https://x.test record=A", 21, "only applies to dns"},
		{"dns example.com record=MX", 17, "record"},
		{"http https://x.test name=", 21, "empty"},
		{"http https://x.test keyword=\"open", 21, "unterminated"},
		{"http https://x.test junk", 21, "key=value"},
		{"domain", 7, "target"},
		{"domain https://example.com", 8, "host name"},
		{"domain localhost", 8, "domain name"},
		{"smtp", 5, "target"},
		{"smtp host:0", 6, "port"},
		{"smtp host:x", 6, "port"},
		{"smtp host starttls=maybe", 11, "starttls"},
		{"smtp host:465 starttls=off", 15, "implicit TLS"},
		{"imap host:993 starttls=require", 15, "implicit TLS"},
		{"tcp a:1 starttls=auto", 9, "only applies to smtp and imap"},
		{"domain example.com starttls=auto", 20, "only applies to smtp and imap"},
		{"domain example.com keyword=x", 20, "only applies to http"},
		{"smtp host record=A", 11, "only applies to dns"},
	}
	for _, b := range bad {
		_, err := ParseCheck(b.line)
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

func TestSanitizeNameBounded(t *testing.T) {
	n := sanitizeName(strings.Repeat("A.b/", 40))
	if len(n) > maxNameLen || n == "" {
		t.Fatalf("name %q length %d", n, len(n))
	}
}
