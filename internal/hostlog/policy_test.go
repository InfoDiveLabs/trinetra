package hostlog

import (
	"strings"
	"testing"
)

func TestPolicyAllows(t *testing.T) {
	p := Policy{Patterns: []string{"/var/log/nginx/*.log", "/var/log/app/access.log*"}, Roots: []string{"/var/log"}}
	for _, ok := range []string{"/var/log/nginx/access.log", "/var/log/app/access.log.1", "/var/log/app/access.log.2.gz"} {
		if err := p.Allows(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"/var/log/nginx/access.txt", "/var/log/nginx/sub/a.log", "/var/log/nginx/../auth.log", "/var/log/nginx//a.log",
		"/etc/shadow", "/var/log/nginxx/a.log", "var/log/nginx/a.log", "", "/var/log/nginx/a\x00.log", "/var/log/nginx/"} {
		if err := p.Allows(bad); err == nil {
			t.Errorf("%q allowed", bad)
		}
	}
}

func TestPolicyAllowsNeedsRootAndSkipsDenied(t *testing.T) {
	p := Policy{Patterns: []string{"/srv/app/*.log", "/var/log/*.log"}, Roots: []string{"/var/log"}}
	if err := p.Allows("/srv/app/a.log"); err == nil {
		t.Error("outside the roots")
	}
	if err := p.Allows("/var/log/auth.log"); err == nil {
		t.Error("denied name")
	}
	if err := p.Allows("/var/log/syslog.log"); err != nil {
		t.Error(err)
	}
	if err := (Policy{Patterns: []string{"/var/log/*.log"}}).Allows("/var/log/a.log"); err == nil {
		t.Error("no roots allows nothing")
	}
	nested := Policy{Patterns: []string{"/var/log/nginx/*.log"}, Roots: []string{"/var/log", "/var/log/nginx"}}
	if err := nested.Allows("/var/log/nginx/a.log"); err != nil {
		t.Error(err)
	}
	nested.Patterns = []string{"/var/log/nginx/auth.log*"}
	if err := nested.Allows("/var/log/nginx/auth.log"); err == nil {
		t.Error("denied relative to the inner root")
	}
}

func TestPolicyErrorsDoNotTellDeniedFromUnmatched(t *testing.T) {
	p := Policy{Patterns: []string{"/var/log/*.log"}, Roots: []string{"/var/log"}}
	a, b := p.Allows("/var/log/auth.log"), p.Allows("/var/log/nonexistent.txt")
	if a == nil || b == nil || a.Error() != b.Error() || strings.Contains(a.Error(), "auth") {
		t.Fatalf("%v / %v", a, b)
	}
}

func TestDeniedNames(t *testing.T) {
	for _, d := range []string{"/var/log/auth.log", "/var/log/auth.log.1", "/var/log/secure", "/var/log/btmp", "/var/log/wtmp.1", "/var/log/lastlog",
		"/var/log/faillog", "/var/log/tallylog", "/var/log/sudo.log", "/var/log/audit/audit.log", "/var/log/journal/x/system.journal",
		"/var/log/private/x.log", "/var/log/sssd/sssd.log", "/var/log/sudo-io/00/00/01/log"} {
		if !Denied("/var/log", d) {
			t.Errorf("%s not denied", d)
		}
	}
	for _, d := range []string{"/var/log/syslog", "/var/log/nginx/auth.log", "/var/log/nginx/secure.log"} {
		if Denied("/var/log", d) {
			t.Errorf("%s denied", d)
		}
	}
	if !Denied("/var/log", "/etc/shadow") {
		t.Error("a path outside the root is denied")
	}
}

func TestPatternAllowedAtInstall(t *testing.T) {
	roots := []string{"/var/log"}
	if err := PatternAllowed("/srv/app/*.log", roots); err == nil || !strings.Contains(err.Error(), "plugins.log_roots") {
		t.Fatalf("outside: %v", err)
	}
	if err := PatternAllowed("/var/log/audit/*.log", roots); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("audit: %v", err)
	}
	for _, ok := range []string{"/var/log/*.log", "/var/log/nginx/*.log", "/var/log/syslog", "/var/log/auth.log*"} {
		if err := PatternAllowed(ok, roots); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	if err := PatternAllowed("/srv/app/*.log", append(roots, "/srv/app")); err != nil {
		t.Fatal(err)
	}
	if err := PatternAllowed("/var/logx/*.log", roots); err == nil {
		t.Fatal("prefix is not containment")
	}
}
