package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newHandlerFixture(t *testing.T) (*httptest.Server, *Engine, *fakeSink) {
	t.Helper()
	clk := &clock{time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	e, sink := newTestEngine(t, "", clk, "a every=1h grace=10m")
	srv := httptest.NewServer(NewHandler(e))
	t.Cleanup(srv.Close)
	return srv, e, sink
}

func do(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHandlerAuth(t *testing.T) {
	srv, e, _ := newHandlerFixture(t)
	good := Token(testSecret, "a")
	for _, p := range []string{"/ping/", "/ping/wrong", "/ping/" + good[:23], "/ping/" + good + "x", "/ping/" + strings.ToUpper(good), "/ping/wrong/fail", "/", "/metrics"} {
		if code, _ := do(t, "GET", srv.URL+p, ""); code != 404 {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
	if e.Rows()[0].Status != "new" {
		t.Fatalf("unauthenticated request changed state: %+v", e.Rows()[0])
	}
	if code, body := do(t, "GET", srv.URL+"/ping/"+good, ""); code != 200 || body != "OK\n" {
		t.Fatalf("%d %q", code, body)
	}
	if e.Rows()[0].Status != "up" {
		t.Fatalf("%+v", e.Rows()[0])
	}
}

func TestHandlerMethods(t *testing.T) {
	srv, _, _ := newHandlerFixture(t)
	url := srv.URL + "/ping/" + Token(testSecret, "a")
	for _, m := range []string{"GET", "POST", "HEAD"} {
		if code, _ := do(t, m, url, ""); code != 200 {
			t.Errorf("%s = %d", m, code)
		}
	}
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		if code, _ := do(t, m, url, ""); code != 405 {
			t.Errorf("%s = %d, want 405", m, code)
		}
	}
}

func TestHandlerExitCodes(t *testing.T) {
	srv, e, sink := newHandlerFixture(t)
	url := srv.URL + "/ping/" + Token(testSecret, "a")
	if code, _ := do(t, "POST", url+"/start", ""); code != 200 {
		t.Fatalf("start %d", code)
	}
	if code, _ := do(t, "POST", url+"/0", "all good"); code != 200 || e.Rows()[0].Status != "up" || e.Rows()[0].Output != "all good" {
		t.Fatalf("exit 0: %d %+v", code, e.Rows()[0])
	}
	if code, _ := do(t, "POST", url+"/2", "rsync: connection refused"); code != 200 || e.Rows()[0].Status != "failed" || e.Rows()[0].Exit != 2 {
		t.Fatalf("exit 2: %d %+v", code, e.Rows()[0])
	}
	if !strings.Contains(sink.bodies["check.a.failed"], "connection refused") {
		t.Fatalf("alert body %q", sink.bodies["check.a.failed"])
	}
	if code, _ := do(t, "GET", url, ""); code != 200 || e.Rows()[0].Status != "up" {
		t.Fatalf("recover: %d", code)
	}
	if code, _ := do(t, "GET", url+"/fail", ""); code != 200 || e.Rows()[0].Status != "failed" || e.Rows()[0].Exit != 1 {
		t.Fatalf("fail: %d %+v", code, e.Rows()[0])
	}
	for _, bad := range []string{"/256", "/-1", "/abc", "/1/2", "/ 1", "/0x1", "/%00"} {
		if code, _ := do(t, "GET", url+bad, ""); code != 400 {
			t.Errorf("%s = %d, want 400", bad, code)
		}
	}
}

func TestHandlerBodyCap(t *testing.T) {
	srv, e, _ := newHandlerFixture(t)
	url := srv.URL + "/ping/" + Token(testSecret, "a")
	big := strings.Repeat("x", maxOutput+5000) + "TAIL"
	if code, _ := do(t, "POST", url+"/1", big); code != 200 {
		t.Fatalf("body under the cap: %d", code)
	}
	if out := e.Rows()[0].Output; len(out) != maxOutput || strings.Contains(out, "TAIL") {
		t.Fatalf("kept %d bytes", len(out))
	}
	if code, _ := do(t, "POST", url+"/1", strings.Repeat("y", maxBody)); code != 200 {
		t.Fatalf("body at the cap: %d", code)
	}
	before := e.Rows()[0]
	if code, _ := do(t, "POST", url+"/0", strings.Repeat("z", maxBody+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body over the cap: %d", code)
	}
	if after := e.Rows()[0]; after.Status != before.Status || !after.LastPing.Equal(before.LastPing) {
		t.Fatalf("oversized ping changed state: %+v", after)
	}
}

func TestHandlerGarbageBody(t *testing.T) {
	srv, e, _ := newHandlerFixture(t)
	url := srv.URL + "/ping/" + Token(testSecret, "a")
	if code, _ := do(t, "POST", url+"/1", "\xff\xfe\x00\x01 binary \x1b[31m"); code != 200 {
		t.Fatalf("%d", code)
	}
	if out := e.Rows()[0].Output; strings.ContainsAny(out, "\xff\x00\x1b") {
		t.Fatalf("output %q", out)
	}
}
