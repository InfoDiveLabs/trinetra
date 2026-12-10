package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

var initSafego sync.Once

func useWebSafego() {
	initSafego.Do(func() {
		safego.Init(safego.Config{Ctx: context.Background(), Report: func(p safego.Panic) {
			errlog.For("web").Panic(p.Value, p.Stack, p.Frame)
		}})
	})
}

func TestHandlerPanicIs500AndRecorded(t *testing.T) {
	useWebSafego()
	sink := &reportSink{}
	_, fwd := withForwardDefault(t, sink.report)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("handler boom") })
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("fine")) })
	srv := httptest.NewServer(recoverHandler(mux))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/boom")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/ok")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("second request: %v %v", resp, err)
	}
	resp.Body.Close()

	fwd.Close()
	recs, _ := sink.snapshot()
	if len(recs) != 1 {
		t.Fatalf("forwarded %+v", recs)
	}
	r := recs[0]
	if r.Component != "web" || r.Level != errlog.LevelError || !strings.Contains(r.Msg, "handler boom") || !strings.Contains(r.Stack, "goroutine") {
		t.Fatalf("record %+v", r)
	}
}

func TestServersHaveErrorLog(t *testing.T) {
	for _, s := range []*http.Server{newServer(http.NotFoundHandler())} {
		if s.ErrorLog == nil {
			t.Fatal("http.Server without ErrorLog")
		}
	}
}
