package main

import (
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

type listener struct {
	handler http.Handler
	report  func(state, msg string)

	mu      sync.Mutex
	addr    string
	srv     *http.Server
	bound   string
	stopped chan struct{}
}

// apply (re)binds when addr changed and returns the bound address, or an error.
func (l *listener) apply(addr string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil && l.addr == addr {
		return l.bound, nil
	}
	l.stopLocked()
	l.addr = addr
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: l.handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.report("error", err.Error())
		}
	}()
	l.srv, l.stopped, l.bound = srv, stopped, ln.Addr().String()
	return l.bound, nil
}

func (l *listener) stopLocked() {
	if l.srv == nil {
		return
	}
	_ = l.srv.Close()
	<-l.stopped
	l.srv, l.stopped, l.bound, l.addr = nil, nil, "", ""
}

func (l *listener) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopLocked()
}

func (l *listener) boundAddr() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bound
}
