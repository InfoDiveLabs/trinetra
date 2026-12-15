package web

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

func TestContainerLogsStreamAdminStreamsNDJSONAndCancels(t *testing.T) {
	d, _, _ := configTestDeps(t)
	ch := make(chan core.LogLine, 4)
	cancelled := make(chan struct{})
	var gotName string
	var gotTail int
	d.API = fakeAPI{followLogs: func(ctx context.Context, name string, tail int) (<-chan core.LogLine, error) {
		gotName, gotTail = name, tail
		go func() { <-ctx.Done(); close(cancelled) }()
		return ch, nil
	}}
	users, sessions := newUserStore(d.StateDir), newSessionStore(d.StateDir)
	srv := httptest.NewServer(newHandler(d))
	defer srv.Close()
	seed := seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/api/container/logs/stream?name=web&tail=5")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/container/logs/stream?name=web&tail=5", nil)
	req.Header = seed.Header
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("status %d ct %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	ch <- core.LogLine{Text: "<b>hi</b>", Dropped: 3}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"t\":\"\\u003cb\\u003ehi\\u003c/b\\u003e\",\"d\":3}\n"; line != want {
		t.Errorf("line = %q, want %q", line, want)
	}
	if gotName != "web" || gotTail != 5 {
		t.Errorf("api got %q/%d", gotName, gotTail)
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("api context not cancelled after client abort")
	}
}

func TestContainerLogsStreamGating(t *testing.T) {
	d, _, _ := configTestDeps(t)
	d.API = fakeAPI{followLogs: func(context.Context, string, int) (<-chan core.LogLine, error) {
		return nil, errors.New("too many concurrent log streams")
	}}
	h := newHandler(d)
	users, sessions := newUserStore(d.StateDir), newSessionStore(d.StateDir)
	do := func(role Role, path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, seedSignedInRequest(t, users, sessions, role, http.MethodGet, path))
		return rr
	}
	if rr := do(RoleViewer, "/api/container/logs/stream?name=web"); rr.Code == 200 {
		t.Errorf("viewer got 200")
	}
	if rr := do(RoleAdmin, "/api/container/logs/stream"); rr.Code != 400 {
		t.Errorf("missing name = %d", rr.Code)
	}
	if rr := do(RoleAdmin, "/api/container/logs/stream?name=web&tail=-1"); rr.Code != 400 {
		t.Errorf("bad tail = %d", rr.Code)
	}
	if rr := do(RoleAdmin, "/api/container/logs/stream?name=web"); rr.Code != 429 {
		t.Errorf("cap = %d, want 429", rr.Code)
	}
	for _, p := range []string{"/public/api/container/logs/stream?name=web", "/api/container/logs/stream?name=web"} {
		anon := httptest.NewRecorder()
		h.ServeHTTP(anon, httptest.NewRequest(http.MethodGet, p, nil))
		if anon.Code == 200 {
			t.Errorf("unauthenticated %s served", p)
		}
	}
}

func TestContainerLogsStreamRemoteNodeNotImplemented(t *testing.T) {
	d := nodeScopedDeps(t, fakeAPI{}, fakeAPI{})
	h := newHandler(d)
	users, sessions := newUserStore(d.StateDir), newSessionStore(d.StateDir)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, seedSignedInRequest(t, users, sessions, RoleAdmin, http.MethodGet, "/n/child1/api/container/logs/stream?name=web"))
	if rr.Code != http.StatusNotImplemented || !strings.Contains(rr.Body.String(), "remote") {
		t.Errorf("status %d body %s", rr.Code, rr.Body.String())
	}
}
