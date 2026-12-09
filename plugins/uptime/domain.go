package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultRDAPBase   = "https://rdap.org"
	domainMinInterval = 12 * time.Hour
	maxRedirects      = 5
	domainTimeout     = 30 * time.Second
)

type rdapEntry struct {
	expiry time.Time
	at     time.Time
}

func effectiveInterval(c Check, def time.Duration) time.Duration {
	iv := c.Interval
	if iv <= 0 {
		iv = def
	}
	if c.Kind == KindDomain && iv < domainMinInterval {
		iv = domainMinInterval
	}
	return iv
}

// effectiveTimeout is the check timeout, or domainTimeout for a domain check with no explicit timeout (RDAP via rdap.org can be slow).
func effectiveTimeout(c Check, def time.Duration) time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	if c.Kind == KindDomain && def < domainTimeout {
		return domainTimeout
	}
	return def
}

func (p *Prober) rdapBase() string {
	if p.RDAPBase != "" {
		return strings.TrimRight(p.RDAPBase, "/")
	}
	return defaultRDAPBase
}

func (p *Prober) domain(ctx context.Context, c Check) Result {
	start := time.Now()
	expiry, err := p.rdapExpiry(ctx, c.Target)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return fail(start, "RDAP lookup timed out")
		}
		return fail(start, "%v", err)
	}
	res := Result{Latency: time.Since(start), HasDomain: true, DomainDays: daysUntil(expiry, p.now())}
	if res.DomainDays < 0 {
		res.Detail = "expired " + strings.TrimSuffix(daysText(res.DomainDays), " (expired)")
		return res
	}
	res.OK = true
	res.Detail = "expires in " + daysText(res.DomainDays)
	return res
}

func (p *Prober) rdapExpiry(ctx context.Context, name string) (time.Time, error) {
	p.rdapMu.Lock()
	e, hit := p.rdapCache[name]
	p.rdapMu.Unlock()
	if hit && p.now().Sub(e.at) < domainMinInterval {
		return e.expiry, nil
	}
	expiry, err := p.fetchRDAP(ctx, name)
	if err != nil {
		return time.Time{}, err
	}
	p.rdapMu.Lock()
	if p.rdapCache == nil {
		p.rdapCache = map[string]rdapEntry{}
	}
	p.rdapCache[name] = rdapEntry{expiry: expiry, at: p.now()}
	p.rdapMu.Unlock()
	return expiry, nil
}

func (p *Prober) fetchRDAP(ctx context.Context, name string) (time.Time, error) {
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: p.RootCAs, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.rdapBase()+"/domain/"+url.PathEscape(name), nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	req.Header.Set("User-Agent", "trinetra-uptime")
	resp, err := client.Do(req)
	if err != nil {
		return time.Time{}, unwrapURLError(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return time.Time{}, errors.New("domain not found in RDAP (unknown domain or TLD)")
	case resp.StatusCode == http.StatusTooManyRequests:
		return time.Time{}, errors.New("RDAP rate limited (429)")
	case resp.StatusCode != http.StatusOK:
		return time.Time{}, fmt.Errorf("RDAP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
	if err != nil {
		return time.Time{}, fmt.Errorf("read RDAP response: %v", err)
	}
	var doc struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return time.Time{}, errors.New("invalid RDAP response")
	}
	for _, ev := range doc.Events {
		if !strings.EqualFold(ev.Action, "expiration") {
			continue
		}
		if t, err := time.Parse(time.RFC3339, ev.Date); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("no valid expiration event in RDAP response")
}
