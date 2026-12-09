package main

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxBody = 100 << 10

// Valid reports whether token belongs to a configured check.
func (e *Engine) Valid(token string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.lookupLocked(token)
	return ok
}

// NewHandler serves /ping/<token>[/start|/fail|/<exit-code>] for GET, HEAD and POST.
func NewHandler(e *Engine) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ping/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		token, sub, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/ping/"), "/")
		if !e.Valid(token) {
			http.NotFound(w, r)
			return
		}
		kind, exit := PingSuccess, 0
		switch {
		case sub == "":
		case sub == "start":
			kind = PingStart
		case sub == "fail":
			kind, exit = PingFail, 1
		default:
			n, err := strconv.Atoi(sub)
			if err != nil || n < 0 || n > 255 || strings.Contains(sub, "/") {
				http.Error(w, "bad exit code", http.StatusBadRequest)
				return
			}
			exit = n
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(body) > maxOutput {
			body = body[:maxOutput]
		}
		if !e.Ping(token, kind, exit, string(body)) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "OK\n")
	})
	return mux
}
