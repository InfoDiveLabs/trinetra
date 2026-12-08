package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func rdapServer(t *testing.T, expiry string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/domain/example.com":
			fmt.Fprintf(w, `{"events":[{"eventAction":"registration","eventDate":"2001-01-01T00:00:00Z"},{"eventAction":"expiration","eventDate":%q}]}`, expiry)
		case "/domain/noexpiry.com":
			w.Write([]byte(`{"events":[{"eventAction":"registration","eventDate":"2001-01-01T00:00:00Z"}]}`))
		case "/domain/baddate.com":
			w.Write([]byte(`{"events":[{"eventAction":"expiration","eventDate":"soon"}]}`))
		case "/domain/garbage.com":
			w.Write([]byte(`<html>not json`))
		case "/domain/empty.com":
		case "/domain/limited.com":
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "/domain/hop.com":
			http.Redirect(w, r, "/registry/domain/example.com", http.StatusFound)
		case "/registry/domain/example.com":
			fmt.Fprintf(w, `{"events":[{"eventAction":"Expiration","eventDate":%q}]}`, expiry)
		case "/domain/loop.com":
			http.Redirect(w, r, "/domain/loop.com", http.StatusFound)
		default:
			http.Error(w, `{"errorCode":404}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDomainCheck(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	srv := rdapServer(t, now.Add(45*24*time.Hour).Format(time.RFC3339))
	p := &Prober{RDAPBase: srv.URL, Now: func() time.Time { return now }}

	r := probe(p, Check{Kind: KindDomain, Target: "example.com"})
	if !r.OK || !r.HasDomain || r.DomainDays < 44.9 || r.DomainDays > 45.1 || !strings.Contains(r.Detail, "45 days") {
		t.Fatalf("expiring in 45 days: %+v", r)
	}
	if r := probe(p, Check{Kind: KindDomain, Target: "hop.com"}); !r.OK || !r.HasDomain {
		t.Fatalf("redirect should be followed: %+v", r)
	}
	for _, c := range []struct{ host, want string }{
		{"nosuch.invalidtld", "not found"},
		{"noexpiry.com", "expiration"},
		{"baddate.com", "expiration"},
		{"garbage.com", "RDAP"},
		{"empty.com", "RDAP"},
		{"limited.com", "429"},
		{"loop.com", "redirect"},
	} {
		r := probe(p, Check{Kind: KindDomain, Target: c.host})
		if r.OK || r.HasDomain || !strings.Contains(r.Detail, c.want) {
			t.Errorf("%s: want down mentioning %q, got %+v", c.host, c.want, r)
		}
	}
}

func TestDomainCheckExpiredIsDown(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	srv := rdapServer(t, now.Add(-3*24*time.Hour).Format(time.RFC3339))
	r := probe(&Prober{RDAPBase: srv.URL, Now: func() time.Time { return now }}, Check{Kind: KindDomain, Target: "example.com"})
	if r.OK || !r.HasDomain || r.DomainDays > -2.9 || !strings.Contains(r.Detail, "expired") {
		t.Fatalf("expired domain: %+v", r)
	}
}

func TestDomainCheckRefusedAndTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }))
	defer slow.Close()
	p := &Prober{RDAPBase: slow.URL}
	if r := p.Run(context.Background(), Check{Kind: KindDomain, Target: "example.com"}, 50*time.Millisecond); r.OK || r.Detail == "" {
		t.Fatalf("timeout: %+v", r)
	}
	addr := slow.URL
	slow.Close()
	if r := (&Prober{RDAPBase: addr}).Run(context.Background(), Check{Kind: KindDomain, Target: "example.com"}, time.Second); r.OK {
		t.Fatalf("refused: %+v", r)
	}
}

func TestDomainTimeoutDetailIsClear(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }))
	defer slow.Close()
	r := (&Prober{RDAPBase: slow.URL}).Run(context.Background(), Check{Kind: KindDomain, Target: "example.com"}, 50*time.Millisecond)
	if r.OK || r.Detail != "RDAP lookup timed out" {
		t.Fatalf("detail = %q", r.Detail)
	}
}

func TestDomainTimeoutDefault(t *testing.T) {
	if got := effectiveTimeout(Check{Kind: KindDomain}, 10*time.Second); got != domainTimeout {
		t.Fatalf("domain default = %s", got)
	}
	if got := effectiveTimeout(Check{Kind: KindDomain}, 45*time.Second); got != 45*time.Second {
		t.Fatalf("larger default kept: %s", got)
	}
	if got := effectiveTimeout(Check{Kind: KindDomain, Timeout: 5 * time.Second}, 10*time.Second); got != 5*time.Second {
		t.Fatalf("explicit timeout = %s", got)
	}
	if got := effectiveTimeout(Check{Kind: KindTLS}, 10*time.Second); got != 10*time.Second {
		t.Fatalf("tls = %s", got)
	}
	var got atomic.Int64
	s := NewScheduler(func(_ context.Context, c Check, to time.Duration) Result {
		got.Store(int64(to))
		return Result{OK: true}
	}, func(Check, Result) {})
	s.jitter = func(time.Duration) time.Duration { return 0 }
	s.Apply([]Check{{Name: "d", Kind: KindDomain}}, time.Minute, 10*time.Second)
	time.Sleep(100 * time.Millisecond)
	s.Stop()
	if time.Duration(got.Load()) != domainTimeout {
		t.Fatalf("scheduler passed %s", time.Duration(got.Load()))
	}
}

func TestDomainLookupsAreCached(t *testing.T) {
	var hits atomic.Int32
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprintf(w, `{"events":[{"eventAction":"expiration","eventDate":%q}]}`, now.Add(10*24*time.Hour).Format(time.RFC3339))
	}))
	defer srv.Close()
	clock := now
	p := &Prober{RDAPBase: srv.URL, Now: func() time.Time { return clock }}
	c := Check{Kind: KindDomain, Target: "example.com"}
	probe(p, c)
	clock = now.Add(11 * time.Hour)
	r := probe(p, c)
	if hits.Load() != 1 || !r.OK || r.DomainDays < 9.5 || r.DomainDays > 9.6 {
		t.Fatalf("hits=%d result=%+v: a run inside 12h must reuse the lookup with updated days", hits.Load(), r)
	}
	clock = now.Add(13 * time.Hour)
	probe(p, c)
	if hits.Load() != 2 {
		t.Fatalf("hits=%d, want a fresh lookup after the cache expires", hits.Load())
	}
}

func TestSchedulerFloorsDomainInterval(t *testing.T) {
	var domainRuns, tcpRuns atomic.Int32
	s := NewScheduler(func(_ context.Context, c Check, _ time.Duration) Result {
		if c.Kind == KindDomain {
			domainRuns.Add(1)
		} else {
			tcpRuns.Add(1)
		}
		return Result{OK: true}
	}, func(Check, Result) {})
	s.jitter = func(time.Duration) time.Duration { return 0 }
	s.Apply([]Check{{Name: "d", Kind: KindDomain, Interval: 20 * time.Millisecond}, {Name: "t", Kind: KindTCP, Interval: 20 * time.Millisecond}}, time.Minute, time.Second)
	time.Sleep(200 * time.Millisecond)
	s.Stop()
	if domainRuns.Load() != 1 || tcpRuns.Load() < 3 {
		t.Fatalf("domain runs = %d (want 1), tcp runs = %d (want several)", domainRuns.Load(), tcpRuns.Load())
	}
	if got := effectiveInterval(Check{Kind: KindDomain}, time.Minute); got != domainMinInterval {
		t.Fatalf("domain interval = %s", got)
	}
	if got := effectiveInterval(Check{Kind: KindDomain, Interval: 48 * time.Hour}, time.Minute); got != 48*time.Hour {
		t.Fatalf("long domain interval = %s", got)
	}
}

type mailSrv struct {
	banner    string
	startTLS  bool
	implicit  bool
	cert      tls.Certificate
	hang      bool
	rejectTLS bool
	seen      chan string
}

func (m *mailSrv) serve(t *testing.T, kind Kind) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if m.implicit {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{m.cert}})
	}
	m.seen = make(chan string, 64)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.handle(c, kind)
		}
	}()
	return ln.Addr().String()
}

func (m *mailSrv) note(s string) {
	select {
	case m.seen <- s:
	default:
	}
}

func (m *mailSrv) handle(c net.Conn, kind Kind) {
	defer c.Close()
	if m.hang {
		time.Sleep(2 * time.Second)
		return
	}
	var conn net.Conn = c
	r := bufio.NewReader(conn)
	say := func(s string) { fmt.Fprint(conn, s+"\r\n") }
	upgrade := func() bool {
		tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{m.cert}})
		if tc.Handshake() != nil {
			return false
		}
		conn, r = tc, bufio.NewReader(tc)
		return true
	}
	if m.banner != "" {
		fmt.Fprint(conn, m.banner+"\r\n")
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		m.note(line)
		up := strings.ToUpper(line)
		if kind == KindSMTP {
			switch {
			case strings.HasPrefix(up, "EHLO"):
				all := []string{"mail.test"}
				if m.startTLS {
					all = append(all, "STARTTLS")
				}
				for i, cp := range all {
					sep := "-"
					if i == len(all)-1 {
						sep = " "
					}
					fmt.Fprint(conn, "250"+sep+cp+"\r\n")
				}
			case up == "STARTTLS":
				if m.rejectTLS {
					say("454 TLS not available")
					continue
				}
				say("220 go ahead")
				if !upgrade() {
					return
				}
			case up == "QUIT":
				say("221 bye")
				return
			default:
				say("500 what")
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			say("* BAD")
			continue
		}
		tag := fields[0]
		switch strings.ToUpper(fields[1]) {
		case "CAPABILITY":
			cp := "* CAPABILITY IMAP4rev1"
			if m.startTLS {
				cp += " STARTTLS"
			}
			say(cp)
			say(tag + " OK done")
		case "STARTTLS":
			if m.rejectTLS {
				say(tag + " NO no tls")
				continue
			}
			say(tag + " OK begin")
			if !upgrade() {
				return
			}
		case "LOGOUT":
			say("* BYE")
			say(tag + " OK bye")
			return
		default:
			say(tag + " BAD")
		}
	}
}

func sawCmd(m *mailSrv, word string) bool {
	deadline := time.After(time.Second)
	for {
		select {
		case s := <-m.seen:
			if strings.Contains(strings.ToUpper(s), word) {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func TestSMTPCheck(t *testing.T) {
	cert, pool := certFor(t, time.Now().Add(20*24*time.Hour))
	p := &Prober{RootCAs: pool}

	plain := &mailSrv{banner: "220 mail.test ESMTP ready"}
	addr := plain.serve(t, KindSMTP)
	r := probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"})
	if !r.OK || r.HasCert || r.Latency <= 0 || !strings.Contains(r.Detail, "mail.test") {
		t.Fatalf("plain smtp, auto: %+v", r)
	}
	if !sawCmd(plain, "QUIT") {
		t.Fatal("QUIT not sent")
	}
	if r := probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "require"}); r.OK || !strings.Contains(r.Detail, "STARTTLS") {
		t.Fatalf("require without STARTTLS must fail: %+v", r)
	}

	st := &mailSrv{banner: "220-hello\r\n220 mail.test ESMTP", startTLS: true, cert: cert}
	addr = st.serve(t, KindSMTP)
	for _, mode := range []string{"auto", "require"} {
		r = probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: mode})
		if !r.OK || !r.HasCert || r.CertDays < 19 || r.CertDays > 21 || !strings.Contains(r.Detail, "days left") {
			t.Fatalf("starttls %s: %+v", mode, r)
		}
	}
	if !sawCmd(st, "STARTTLS") {
		t.Fatal("STARTTLS not sent")
	}
	r = probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "off"})
	if !r.OK || r.HasCert {
		t.Fatalf("starttls=off must not upgrade: %+v", r)
	}
	if r := probe(&Prober{}, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}); r.OK || !r.HasCert {
		t.Fatalf("untrusted cert must be down but still report days: %+v", r)
	}

	bad := &mailSrv{banner: "220 x", startTLS: true, cert: cert, rejectTLS: true}
	addr = bad.serve(t, KindSMTP)
	if r := probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "require"}); r.OK || !strings.Contains(r.Detail, "STARTTLS") {
		t.Fatalf("rejected STARTTLS with require: %+v", r)
	}
	if r := probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}); r.OK || !strings.Contains(r.Detail, "STARTTLS") {
		t.Fatalf("rejected STARTTLS with auto: %+v", r)
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	cert, pool := certFor(t, time.Now().Add(5*24*time.Hour))
	m := &mailSrv{banner: "220 secure.test ESMTP", implicit: true, cert: cert}
	addr := m.serve(t, KindSMTP)
	r := probe(&Prober{RootCAs: pool}, Check{Kind: KindSMTP, Target: addr, Implicit: true})
	if !r.OK || !r.HasCert || r.CertDays < 4 || r.CertDays > 6 {
		t.Fatalf("implicit tls: %+v", r)
	}
	if r := probe(&Prober{RootCAs: pool}, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}); r.OK {
		t.Fatalf("speaking plaintext to a TLS port must fail: %+v", r)
	}
	if r := probe(&Prober{}, Check{Kind: KindSMTP, Target: addr, Implicit: true}); r.OK {
		t.Fatalf("untrusted cert: %+v", r)
	}
}

func TestSMTPBadServers(t *testing.T) {
	p := &Prober{}
	for name, banner := range map[string]string{
		"wrong code":  "554 go away",
		"http":        "HTTP/1.1 400 Bad Request",
		"empty":       "",
		"short":       "22",
		"garbage":     "\x00\x01\x02\xff\xfe",
		"imap banner": "* OK hello",
	} {
		m := &mailSrv{banner: banner}
		addr := m.serve(t, KindSMTP)
		c := p.Run(context.Background(), Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}, 300*time.Millisecond)
		if c.OK || c.Detail == "" {
			t.Errorf("%s: want down with detail, got %+v", name, c)
		}
	}
	longLine := &mailSrv{banner: "220 " + strings.Repeat("a", 100000)}
	addr := longLine.serve(t, KindSMTP)
	if r := probe(p, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}); r.OK {
		t.Fatalf("oversized banner: %+v", r)
	}
	hang := &mailSrv{hang: true}
	addr = hang.serve(t, KindSMTP)
	start := time.Now()
	r := p.Run(context.Background(), Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"}, 100*time.Millisecond)
	if r.OK || time.Since(start) > time.Second {
		t.Fatalf("silent server: %+v after %s", r, time.Since(start))
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	if r := probe(p, Check{Kind: KindSMTP, Target: dead, StartTLS: "auto"}); r.OK {
		t.Fatalf("refused: %+v", r)
	}
}

func TestIMAPCheck(t *testing.T) {
	cert, pool := certFor(t, time.Now().Add(30*24*time.Hour))
	p := &Prober{RootCAs: pool}

	plain := &mailSrv{banner: "* OK [CAPABILITY IMAP4rev1] dovecot ready"}
	addr := plain.serve(t, KindIMAP)
	r := probe(p, Check{Kind: KindIMAP, Target: addr, StartTLS: "auto"})
	if !r.OK || r.HasCert || !strings.Contains(r.Detail, "dovecot") {
		t.Fatalf("plain imap: %+v", r)
	}
	if !sawCmd(plain, "LOGOUT") {
		t.Fatal("LOGOUT not sent")
	}
	if r := probe(p, Check{Kind: KindIMAP, Target: addr, StartTLS: "require"}); r.OK || !strings.Contains(r.Detail, "STARTTLS") {
		t.Fatalf("require without STARTTLS: %+v", r)
	}

	st := &mailSrv{banner: "* OK ready", startTLS: true, cert: cert}
	addr = st.serve(t, KindIMAP)
	r = probe(p, Check{Kind: KindIMAP, Target: addr, StartTLS: "auto"})
	if !r.OK || !r.HasCert || r.CertDays < 29 || r.CertDays > 31 {
		t.Fatalf("imap starttls: %+v", r)
	}
	if r := probe(p, Check{Kind: KindIMAP, Target: addr, StartTLS: "off"}); !r.OK || r.HasCert {
		t.Fatalf("starttls=off: %+v", r)
	}

	rej := &mailSrv{banner: "* OK ready", startTLS: true, cert: cert, rejectTLS: true}
	addr = rej.serve(t, KindIMAP)
	if r := probe(p, Check{Kind: KindIMAP, Target: addr, StartTLS: "auto"}); r.OK || !strings.Contains(r.Detail, "STARTTLS") {
		t.Fatalf("rejected STARTTLS: %+v", r)
	}
}

func TestIMAPImplicitTLS(t *testing.T) {
	cert, pool := certFor(t, time.Now().Add(9*24*time.Hour))
	m := &mailSrv{banner: "* OK imaps ready", implicit: true, cert: cert}
	addr := m.serve(t, KindIMAP)
	r := probe(&Prober{RootCAs: pool}, Check{Kind: KindIMAP, Target: addr, Implicit: true})
	if !r.OK || !r.HasCert || r.CertDays < 8 || r.CertDays > 10 {
		t.Fatalf("implicit tls: %+v", r)
	}
}

func TestIMAPBadServers(t *testing.T) {
	p := &Prober{}
	for name, banner := range map[string]string{
		"no":        "* NO not now",
		"bye":       "* BYE go away",
		"smtp":      "220 mail.test ESMTP",
		"empty":     "",
		"garbage":   "\xff\xfe\x00",
		"untagged":  "*",
		"lowercase": "ok hi",
	} {
		m := &mailSrv{banner: banner}
		addr := m.serve(t, KindIMAP)
		c := p.Run(context.Background(), Check{Kind: KindIMAP, Target: addr, StartTLS: "auto"}, 300*time.Millisecond)
		if c.OK || c.Detail == "" {
			t.Errorf("%s: want down with detail, got %+v", name, c)
		}
	}
	hang := &mailSrv{hang: true}
	addr := hang.serve(t, KindIMAP)
	start := time.Now()
	if r := p.Run(context.Background(), Check{Kind: KindIMAP, Target: addr, StartTLS: "auto"}, 100*time.Millisecond); r.OK || time.Since(start) > time.Second {
		t.Fatalf("silent server: %+v", r)
	}
}

func TestNewKindsAgainstFakeHost(t *testing.T) {
	rdap := rdapServer(t, time.Now().Add(10*24*time.Hour).Format(time.RFC3339))
	cert, pool := certFor(t, time.Now().Add(40*24*time.Hour))
	smtp := &mailSrv{banner: "220 mail.test ESMTP", startTLS: true, cert: cert}
	smtpAddr := smtp.serve(t, KindSMTP)
	imap := &mailSrv{banner: "* OK ready", startTLS: true, cert: cert}
	imapAddr := imap.serve(t, KindIMAP)

	h := pluginsdktest.New(t, "uptime", perms, map[string]any{
		"checks": []string{
			"domain example.com name=reg",
			"smtp " + smtpAddr + " name=mx",
			"imap " + imapAddr + " name=box",
		},
		"default_interval": "30ms",
		"default_timeout":  "2s",
		"domain_warn_days": 30,
	})
	a := newApp(&Prober{RootCAs: pool, RDAPBase: rdap.URL})
	a.sched.jitter = func(time.Duration) time.Duration { return 0 }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)

	waitFor(t, "domain alert", func() bool {
		for _, al := range h.Alerts() {
			if al.Key == "domain.reg.expiring" && al.Severity == "warning" {
				return true
			}
		}
		return false
	})
	waitFor(t, "series", func() bool {
		seen := map[string]bool{}
		for _, p := range h.Published() {
			if len(p.Metrics) > 2 {
				t.Fatalf("publish carries %d series: %v", len(p.Metrics), p.Metrics)
			}
			for k := range p.Metrics {
				seen[k] = true
			}
		}
		return seen["check.reg.up"] && seen["domain.reg.days_left"] && seen["check.mx.up"] && seen["check.mx.latency_ms"]
	})
	for _, al := range h.Alerts() {
		if strings.HasSuffix(al.Key, ".down") {
			t.Fatalf("healthy check raised %+v", al)
		}
	}
	cs, res := a.store.Snapshot()
	if page := ChecksPage(cs, res, a.notes()); len(page) != 2 {
		t.Fatalf("page = %+v", page)
	}
}

func TestMailDetailIsSanitized(t *testing.T) {
	m := &mailSrv{banner: "220 evil\x1b[31m" + strings.Repeat("x", 500)}
	addr := m.serve(t, KindSMTP)
	r := probe(&Prober{}, Check{Kind: KindSMTP, Target: addr, StartTLS: "auto"})
	if !r.OK || len(r.Detail) > 200 || strings.ContainsAny(r.Detail, "\x1b\x00") {
		t.Fatalf("detail not bounded or clean: %q", r.Detail)
	}
}
