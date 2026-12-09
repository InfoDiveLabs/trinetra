package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	maxMailLine  = 2048
	maxMailLines = 50
	maxDetailLen = 80
)

type mailSession struct {
	p     *Prober
	c     Check
	host  string
	start time.Time
	conn  net.Conn
	r     *bufio.Reader
	res   Result
	stop  func() bool
}

func (s *mailSession) bad(format string, a ...any) Result {
	s.res.OK = false
	s.res.Latency = time.Since(s.start)
	s.res.Detail = fmt.Sprintf(format, a...)
	return s.res
}

func (s *mailSession) close() {
	s.stop()
	s.conn.Close()
}

func (s *mailSession) wrap(conn net.Conn) error {
	tc := tls.Client(conn, &tls.Config{ServerName: s.host, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err := tc.Handshake(); err != nil {
		return fmt.Errorf("tls handshake: %w", err)
	}
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return errors.New("no certificate presented")
	}
	s.res.HasCert = true
	s.res.CertDays = daysUntil(certs[0].NotAfter, s.p.now())
	if err := s.p.verifyChain(s.host, certs); err != nil {
		return err
	}
	s.conn, s.r = tc, bufio.NewReader(tc)
	return nil
}

func (p *Prober) mailOpen(ctx context.Context, c Check) (*mailSession, error) {
	host, _, _ := net.SplitHostPort(c.Target)
	s := &mailSession{p: p, c: c, host: host, start: time.Now()}
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.Target)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		raw.SetDeadline(dl)
	}
	s.stop = context.AfterFunc(ctx, func() { raw.Close() })
	s.conn, s.r = raw, bufio.NewReader(raw)
	if c.Implicit {
		if err := s.wrap(raw); err != nil {
			s.close()
			return nil, s.badErr(err)
		}
	}
	return s, nil
}

type resultErr struct{ res Result }

func (e *resultErr) Error() string { return e.res.Detail }

func (s *mailSession) badErr(err error) error { return &resultErr{s.bad("%v", err)} }

func (s *mailSession) send(line string) error {
	_, err := fmt.Fprintf(s.conn, "%s\r\n", line)
	return err
}

func readLine(r *bufio.Reader) (string, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > maxMailLine {
			return "", errors.New("response line too long")
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(buf), "\r\n"), nil
	}
}

func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			continue
		}
		if n++; n > maxDetailLen {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *mailSession) smtpReply() (code string, lines []string, err error) {
	for len(lines) < maxMailLines {
		line, err := readLine(s.r)
		if err != nil {
			return "", nil, err
		}
		if len(line) < 3 || !isDigits(line[:3]) || len(line) > 3 && line[3] != ' ' && line[3] != '-' {
			return "", nil, fmt.Errorf("malformed reply %q", cleanText(line))
		}
		if code == "" {
			code = line[:3]
		}
		text := ""
		if len(line) > 4 {
			text = line[4:]
		}
		lines = append(lines, text)
		if len(line) == 3 || line[3] == ' ' {
			return code, lines, nil
		}
	}
	return "", nil, errors.New("reply too long")
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func (p *Prober) smtp(ctx context.Context, c Check) Result {
	s, err := p.mailOpen(ctx, c)
	if err != nil {
		return openFailure(err, time.Now())
	}
	defer s.close()
	code, lines, err := s.smtpReply()
	if err != nil {
		return s.bad("read banner: %v", err)
	}
	if code != "220" {
		return s.bad("unexpected banner: %s %s", code, cleanText(lines[0]))
	}
	banner := cleanText(lines[0])
	if err := s.send("EHLO trinetra-uptime"); err != nil {
		return s.bad("write: %v", err)
	}
	code, lines, err = s.smtpReply()
	if err != nil {
		return s.bad("read EHLO reply: %v", err)
	}
	if code != "250" {
		return s.bad("EHLO rejected: %s %s", code, cleanText(lines[0]))
	}
	offered := false
	for _, l := range lines[1:] {
		offered = offered || strings.EqualFold(strings.TrimSpace(l), "STARTTLS")
	}
	if !c.Implicit {
		upgrade, err := starttlsDecision(c.StartTLS, offered)
		if err != nil {
			return s.bad("%v", err)
		}
		if upgrade {
			if err := s.send("STARTTLS"); err != nil {
				return s.bad("write: %v", err)
			}
			code, lines, err = s.smtpReply()
			if err != nil {
				return s.bad("read STARTTLS reply: %v", err)
			}
			if code != "220" {
				return s.bad("STARTTLS rejected: %s %s", code, cleanText(lines[0]))
			}
			if err := s.wrap(s.conn); err != nil {
				return s.bad("%v", err)
			}
		}
	}
	if s.send("QUIT") == nil {
		s.smtpReply()
	}
	return s.ok(banner)
}

func starttlsDecision(mode string, offered bool) (bool, error) {
	switch {
	case mode == "off":
		return false, nil
	case offered:
		return true, nil
	case mode == "require":
		return false, errors.New("STARTTLS required but not offered")
	}
	return false, nil
}

func (s *mailSession) ok(text string) Result {
	s.res.OK = true
	s.res.Latency = time.Since(s.start)
	s.res.Detail = text
	if s.res.HasCert {
		s.res.Detail = fmt.Sprintf("%s, %.0f days left", text, s.res.CertDays)
	}
	return s.res
}

func openFailure(err error, start time.Time) Result {
	var re *resultErr
	if errors.As(err, &re) {
		return re.res
	}
	return fail(start, "%v", err)
}

func (s *mailSession) imapTagged(tag string) (final string, untagged []string, err error) {
	for i := 0; i < maxMailLines; i++ {
		line, err := readLine(s.r)
		if err != nil {
			return "", nil, err
		}
		if strings.HasPrefix(line, tag+" ") {
			return line[len(tag)+1:], untagged, nil
		}
		untagged = append(untagged, line)
	}
	return "", nil, errors.New("reply too long")
}

func imapOK(final string) bool {
	return len(final) >= 2 && strings.EqualFold(final[:2], "OK") && (len(final) == 2 || final[2] == ' ')
}

func (p *Prober) imap(ctx context.Context, c Check) Result {
	s, err := p.mailOpen(ctx, c)
	if err != nil {
		return openFailure(err, time.Now())
	}
	defer s.close()
	greeting, err := readLine(s.r)
	if err != nil {
		return s.bad("read greeting: %v", err)
	}
	if up := strings.ToUpper(greeting); !strings.HasPrefix(up, "* OK") || len(up) > 4 && up[4] != ' ' {
		return s.bad("unexpected greeting: %s", cleanText(greeting))
	}
	text := cleanText(strings.TrimPrefix(greeting[4:], " "))
	if err := s.send("a1 CAPABILITY"); err != nil {
		return s.bad("write: %v", err)
	}
	final, caps, err := s.imapTagged("a1")
	if err != nil {
		return s.bad("read CAPABILITY reply: %v", err)
	}
	if !imapOK(final) {
		return s.bad("CAPABILITY rejected: %s", cleanText(final))
	}
	offered := false
	for _, l := range caps {
		if strings.HasPrefix(strings.ToUpper(l), "* CAPABILITY") {
			for _, f := range strings.Fields(l) {
				offered = offered || strings.EqualFold(f, "STARTTLS")
			}
		}
	}
	if !c.Implicit {
		upgrade, err := starttlsDecision(c.StartTLS, offered)
		if err != nil {
			return s.bad("%v", err)
		}
		if upgrade {
			if err := s.send("a2 STARTTLS"); err != nil {
				return s.bad("write: %v", err)
			}
			final, _, err := s.imapTagged("a2")
			if err != nil {
				return s.bad("read STARTTLS reply: %v", err)
			}
			if !imapOK(final) {
				return s.bad("STARTTLS rejected: %s", cleanText(final))
			}
			if err := s.wrap(s.conn); err != nil {
				return s.bad("%v", err)
			}
		}
	}
	if s.send("a3 LOGOUT") == nil {
		s.imapTagged("a3")
	}
	return s.ok(text)
}

func (p *Prober) verifyChain(host string, certs []*x509.Certificate) error {
	inter := x509.NewCertPool()
	for _, ic := range certs[1:] {
		inter.AddCert(ic)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{DNSName: host, Roots: p.RootCAs, Intermediates: inter, CurrentTime: p.now()})
	return err
}
