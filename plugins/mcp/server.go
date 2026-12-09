package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxBody      = 1 << 20
	maxResponse  = 1 << 20
	maxInFlight  = 8
	endpointPath = "/mcp"
)

type settings struct {
	listen  string
	token   string
	origins []string
}

type server struct {
	src    source
	report func(state, msg string)
	slots  chan struct{}

	applyMu sync.Mutex
	mu      sync.Mutex
	cur     settings
	srv     *http.Server
	bound   string
	stopped chan struct{}
}

func newServer(src source, report func(state, msg string)) *server {
	return &server{src: src, report: report, slots: make(chan struct{}, maxInFlight)}
}

func (s *server) addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bound
}

func (s *server) settings() settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

func (s *server) apply(c settings) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if state, msg := s.swap(c); state != "" {
		s.report(state, msg)
	}
}

func (s *server) swap(c settings) (state, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.token == "" {
		s.stopLocked()
		s.cur = c
		return "error", "token is required; the server is not listening"
	}
	if s.srv != nil && s.cur.listen == c.listen {
		s.cur = c
		return "", ""
	}
	s.stopLocked()
	s.cur = c
	ln, err := net.Listen("tcp", c.listen)
	if err != nil {
		return "error", "listen " + c.listen + ": " + err.Error()
	}
	srv := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.report("error", err.Error())
		}
	}()
	s.srv, s.stopped, s.bound = srv, stopped, ln.Addr().String()
	return "ok", "serving on " + s.bound + endpointPath
}

func (s *server) stopLocked() {
	if s.srv == nil {
		return
	}
	_ = s.srv.Close()
	<-s.stopped
	s.srv, s.stopped, s.bound = nil, nil, ""
}

func (s *server) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(endpointPath, s.serveMCP)
	return mux
}

func tokenMatches(token, header string) bool {
	if token == "" {
		return false
	}
	got, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func originAllowed(origin string, extra []string) bool {
	if origin == "" {
		return true
	}
	for _, o := range extra {
		if strings.EqualFold(o, origin) {
			return true
		}
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		out = append(out, strings.TrimRight(f, "/"))
	}
	return out
}

func acceptsJSON(accept string) bool {
	if accept == "" {
		return true
	}
	for _, part := range strings.Split(accept, ",") {
		mt := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if mt == "application/json" || mt == "application/*" || mt == "*/*" {
			return true
		}
	}
	return false
}
