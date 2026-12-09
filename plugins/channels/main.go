// Command trinetra-plugin-channels is the Trinetra channels plugin: Teams, Matrix, PagerDuty, Opsgenie and Pushover delivery.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	reqTimeout   = 8 * time.Second
	maxRespBytes = 64 << 10
)

// Vendor endpoints; tests point them at httptest servers.
var (
	pagerdutyURL = "https://events.pagerduty.com/v2/enqueue"
	opsgenieURLs = map[string]string{"us": "https://api.opsgenie.com", "eu": "https://api.eu.opsgenie.com"}
	pushoverURL  = "https://api.pushover.net/1/messages.json"
)

var httpClient = &http.Client{
	Timeout:       reqTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type handler func(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error

func newPlugin() *pluginsdk.Plugin {
	p := pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
	handlers := map[string]handler{
		"teams": deliverTeams, "matrix": deliverMatrix, "pagerduty": deliverPagerDuty,
		"opsgenie": deliverOpsgenie, "pushover": deliverPushover,
	}
	okMsg := fmt.Sprintf("%d channel kinds", len(handlers))
	p.OnConfig(func(pluginsdk.Config) {
		_ = p.ReportStatus("ok", okMsg)
	})
	for kind, h := range handlers {
		p.HandleDeliver(kind, reporting(p, kind, okMsg, h))
	}
	return p
}

func reporting(p *pluginsdk.Plugin, kind, okMsg string, h handler) handler {
	return func(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
		err := h(ctx, s, a)
		if err != nil {
			_ = p.ReportStatus("degraded", clip(kind+" delivery failed: "+err.Error(), 300))
		} else {
			_ = p.ReportStatus("ok", okMsg)
		}
		return err
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newPlugin().Run(ctx); err != nil {
		log.Fatal(err)
	}
}

type response struct {
	status int
	body   []byte
}

// send performs one request and returns the status and a bounded body. Errors never contain secrets or the request URL.
func send(ctx context.Context, method, target string, header map[string]string, body []byte, secrets ...string) (response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return response{}, errors.New("invalid request")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return response{}, fmt.Errorf("request failed: %s", redact(err.Error(), append(secrets, target)...))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	return response{status: resp.StatusCode, body: b}, nil
}

func ok2xx(r response) bool { return r.status >= 200 && r.status < 300 }

// httpError describes a failed response, quoting a short redacted snippet of the body.
func httpError(vendor string, r response, secrets ...string) error {
	snip := clip(redact(strings.Join(strings.Fields(string(r.body)), " "), secrets...), 200)
	if snip == "" {
		return fmt.Errorf("%s: HTTP %d", vendor, r.status)
	}
	return fmt.Errorf("%s: HTTP %d: %s", vendor, r.status, snip)
}

func redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// clip shortens s to at most n runes, ending in an ellipsis when cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func need(s map[string]string, keys ...string) error {
	for _, k := range keys {
		if strings.TrimSpace(s[k]) == "" {
			return fmt.Errorf("setting %q is required", k)
		}
	}
	return nil
}

func get(s map[string]string, k string) string { return strings.TrimSpace(s[k]) }

// checkURL requires https, or http only to a loopback host.
func checkURL(raw, what string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("%s is not a valid URL", what)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("%s must use https", what)
		}
	default:
		return nil, fmt.Errorf("%s must use https", what)
	}
	return u, nil
}

func isRecover(a pluginsdk.DeliverAlert) bool { return a.Kind == "recover" }

func label(a pluginsdk.DeliverAlert) string {
	switch a.Kind {
	case "recover":
		return "RECOVERED"
	case "test":
		return "TEST"
	}
	switch a.Severity {
	case "critical":
		return "CRITICAL"
	case "warning":
		return "WARNING"
	}
	return "INFO"
}

func titleOf(a pluginsdk.DeliverAlert) string {
	t := a.Title
	if t == "" {
		t = a.Key
	}
	return t
}

func hostName(a pluginsdk.DeliverAlert) string {
	if a.Node != "" {
		return a.Node
	}
	return "trinetra"
}

func when(a pluginsdk.DeliverAlert) time.Time {
	if a.Time > 0 {
		return time.Unix(a.Time, 0).UTC()
	}
	return time.Now().UTC()
}

// idKey returns key unchanged when it fits in max bytes, else a stable digest.
func idKey(key string, max int) string {
	if key == "" {
		key = "trinetra"
	}
	if len(key) <= max {
		return key
	}
	h := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(h[:])
}
