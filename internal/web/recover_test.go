package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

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

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func selfSigned(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestServingModesLogThroughErrlog(t *testing.T) {
	sink := &reportSink{}
	buf, fwd := withForwardDefault(t, sink.report)
	twice := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.WriteHeader(http.StatusInternalServerError)
	})

	proxyAddr := freeAddr(t)
	stop, err := serveProxy(Deps{Listen: proxyAddr}, twice)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	certFile, keyFile := selfSigned(t)
	tlsAddr := freeAddr(t)
	stopTLS, err := serveManual(Deps{Listen: tlsAddr}, twice, certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	defer stopTLS()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	for _, u := range []string{"http://" + proxyAddr + "/", "https://" + tlsAddr + "/"} {
		resp, err := client.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	line := regexp.MustCompile(`(?m)^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d http: superfluous response\.WriteHeader call`)
	waitFor(t, "two server error lines", func() bool { return len(line.FindAllString(buf.String(), -1)) == 2 })
	fwd.Close()
	recs, _ := sink.snapshot()
	n := 0
	for _, r := range recs {
		if r.Component == "web" && strings.Contains(r.Msg, "superfluous") {
			n += max(1, r.Count)
		}
	}
	if n != 2 {
		t.Fatalf("forwarded %+v", recs)
	}
}

func TestEveryServerComesFromNewServer(t *testing.T) {
	src, err := os.ReadFile("serving.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(src), "http.Server{"); n != 1 {
		t.Fatalf("serving.go builds %d http.Server literals; build them with newServer", n)
	}
	if s := newServer(http.NotFoundHandler()); s.ErrorLog == nil {
		t.Fatal("newServer sets no ErrorLog")
	}
}

func TestHandlerAbortIsNotReported(t *testing.T) {
	useWebSafego()
	sink := &reportSink{}
	_, fwd := withForwardDefault(t, sink.report)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /abort", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	srv := httptest.NewServer(recoverHandler(mux))
	defer srv.Close()
	if resp, err := http.Get(srv.URL + "/abort"); err == nil {
		resp.Body.Close()
		t.Fatalf("aborted request answered %d", resp.StatusCode)
	}
	fwd.Close()
	if recs, _ := sink.snapshot(); len(recs) != 0 {
		t.Fatalf("abort reported: %+v", recs)
	}
}
