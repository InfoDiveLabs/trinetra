package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mustClient(t *testing.T, base, auth string, verify bool, ca string, timeout time.Duration) *apiClient {
	t.Helper()
	tc, err := tlsConfig(verify, ca)
	if err != nil {
		t.Fatal(err)
	}
	c, err := newClient(base, auth, tc, timeout)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClientTLSModes(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()

	strict := mustClient(t, f.URL, pveAuth, true, "", 2*time.Second)
	if _, err := strict.get(ctx, "/api2/json/nodes", nil); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("verified TLS against a self-signed cert: err = %v", err)
	}
	loose := mustClient(t, f.URL, pveAuth, false, "", 2*time.Second)
	if _, err := loose.get(ctx, "/api2/json/nodes", nil); err != nil {
		t.Fatalf("verify_tls=false: %v", err)
	}
	pinned := mustClient(t, f.URL, pveAuth, true, f.caPEM(), 2*time.Second)
	if _, err := pinned.get(ctx, "/api2/json/nodes", nil); err != nil {
		t.Fatalf("ca_pem: %v", err)
	}
}

func TestTLSConfigRejectsBadPEM(t *testing.T) {
	for _, pem := range []string{"not a certificate", "-----BEGIN CERTIFICATE-----\nZ2FyYmFnZQ==\n-----END CERTIFICATE-----"} {
		if _, err := tlsConfig(true, pem); err == nil {
			t.Errorf("tlsConfig accepted %q", pem)
		}
	}
	if _, err := tlsConfig(true, ""); err != nil {
		t.Fatal(err)
	}
}

func TestClientErrors(t *testing.T) {
	f := newFakePVE(t)
	ctx := context.Background()
	bad := mustClient(t, f.URL, "PVEAPIToken=root@pam!x=wrong", false, "", 2*time.Second)
	_, err := bad.get(ctx, "/api2/json/nodes", nil)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != 401 || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("401: err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("error leaks the token: %v", err)
	}

	f.setFail(503)
	ok := mustClient(t, f.URL, pveAuth, false, "", 2*time.Second)
	_, err = ok.get(ctx, "/api2/json/nodes", nil)
	if !errors.As(err, &ae) || ae.Status != 503 {
		t.Fatalf("503: err = %v", err)
	}
	f.setFail(0)

	f.mu.Lock()
	f.delay = 400 * time.Millisecond
	f.mu.Unlock()
	slow := mustClient(t, f.URL, pveAuth, false, "", 100*time.Millisecond)
	start := time.Now()
	if _, err = slow.get(ctx, "/api2/json/nodes", nil); err == nil {
		t.Fatal("slow server did not time out")
	}
	if time.Since(start) > 350*time.Millisecond {
		t.Fatalf("timeout took %s", time.Since(start))
	}
	if !strings.Contains(describeErr(err), "timed out") {
		t.Fatalf("describeErr = %q", describeErr(err))
	}
}

func TestClientDoesNotFollowRedirectsOrLeakToken(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	defer other.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer src.Close()
	c := mustClient(t, src.URL, pveAuth, true, "", time.Second)
	if _, err := c.get(context.Background(), "/api2/json/nodes", nil); err == nil {
		t.Fatal("redirect treated as success")
	}
	if leaked {
		t.Fatal("token followed the redirect")
	}
}

func TestClientResponseShapes(t *testing.T) {
	cases := map[string]struct {
		body    string
		wantErr bool
	}{
		"empty":       {"", true},
		"garbage":     {"<html>proxy error</html>", true},
		"no data":     {`{"success":1}`, true},
		"data null":   {`{"data":null}`, false},
		"data list":   {`{"data":[]}`, false},
		"truncated":   {`{"data":[{"a":`, true},
		"huge":        {`{"data":"` + strings.Repeat("x", maxBody+10) + `"}`, true},
		"plain array": {`[1,2]`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.body)) }))
			defer srv.Close()
			c := mustClient(t, srv.URL, pveAuth, true, "", 2*time.Second)
			_, err := c.get(context.Background(), "/x", nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestNewClientRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "pve.local:8006", "ftp://x", "https://", "://bad"} {
		if _, err := newClient(u, pveAuth, nil, time.Second); err == nil {
			t.Errorf("newClient(%q) succeeded", u)
		}
	}
}

func TestClientKeepsBasePath(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	c := mustClient(t, srv.URL+"/proxy/", pveAuth, true, "", time.Second)
	if _, err := c.get(context.Background(), "/api2/json/nodes", map[string][]string{"a": {"b"}}); err != nil {
		t.Fatal(err)
	}
	if got != "/proxy/api2/json/nodes?a=b" {
		t.Fatalf("request = %q", got)
	}
}
