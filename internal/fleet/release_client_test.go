package fleet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func customServer(t *testing.T, f *masterFixture, h http.HandlerFunc) string {
	t.Helper()
	return newTLSServer(t, f.ca, f.leaf, h).URL
}

func shipperFor(t *testing.T, f *masterFixture, url string) *Shipper {
	t.Helper()
	childDir := filepath.Join(t.TempDir(), "fleet-child")
	if _, err := Join(context.Background(), joinCode(f, t, 1), "box", "v1", nil, childDir); err != nil {
		t.Fatal(err)
	}
	id, err := LoadIdentity(childDir)
	if err != nil {
		t.Fatal(err)
	}
	if url == "" {
		url = f.srv.URL
	}
	sh := NewShipper(ShipperConfig{MasterURL: url, Pin: f.pin, Identity: id})
	sh.sleep = func(context.Context, time.Duration) bool { return true }
	return sh
}

func readAll(t *testing.T, rc io.ReadCloser) string {
	t.Helper()
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestShipperOpenReleaseAndChannel(t *testing.T) {
	st := &fakeStore{files: map[string][]byte{"0.7.0/manifest.json": []byte("M"), "channel/stable.json": []byte("P")}}
	f := releaseFixture(t, st)
	sh := shipperFor(t, f, "")
	rc, err := sh.OpenRelease(context.Background(), "0.7.0", "manifest.json")
	if err != nil || readAll(t, rc) != "M" {
		t.Fatalf("release: %v", err)
	}
	rc, err = sh.OpenChannel(context.Background(), "stable.json")
	if err != nil || readAll(t, rc) != "P" {
		t.Fatalf("channel: %v", err)
	}
}

func TestShipperOpenReleaseNotFound(t *testing.T) {
	f := releaseFixture(t, &fakeStore{files: map[string][]byte{}})
	sh := shipperFor(t, f, "")
	if _, err := sh.OpenRelease(context.Background(), "0.7.0", "manifest.json"); !errors.Is(err, ErrReleaseNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := sh.OpenChannel(context.Background(), "beta.json"); !errors.Is(err, ErrReleaseNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestShipperOpenReleaseRefusesUnsafeNames(t *testing.T) {
	var hits atomic.Int32
	f := releaseFixture(t, &fakeStore{files: map[string][]byte{}})
	sh := shipperFor(t, f, customServer(t, f, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	for _, c := range [][2]string{{"0.7.0", "../x"}, {"..", "x"}, {"0.7.0", "a/b"}, {"", "x"}, {"0.7.0", ""}, {"0.7.0", `a\b`}} {
		if rc, err := sh.OpenRelease(context.Background(), c[0], c[1]); err == nil {
			rc.Close()
			t.Errorf("OpenRelease(%q, %q) was sent", c[0], c[1])
		}
	}
	if hits.Load() != 0 {
		t.Fatal("a request went out")
	}
}

func TestShipperOpenReleaseRetriesBusy(t *testing.T) {
	var n atomic.Int32
	f := releaseFixture(t, &fakeStore{})
	sh := shipperFor(t, f, customServer(t, f, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			w.Header().Set("Retry-After", "7")
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("OK"))
	}))
	var waits []time.Duration
	sh.sleep = func(_ context.Context, d time.Duration) bool { waits = append(waits, d); return true }
	rc, err := sh.OpenRelease(context.Background(), "0.7.0", "bin")
	if err != nil || readAll(t, rc) != "OK" {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != 3 || len(waits) != 2 || waits[0] != 7*time.Second {
		t.Fatalf("requests %d waits %v", n.Load(), waits)
	}
}

func TestShipperOpenReleaseCancelStopsRetries(t *testing.T) {
	f := releaseFixture(t, &fakeStore{})
	var n atomic.Int32
	sh := shipperFor(t, f, customServer(t, f, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "15")
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	sh.sleep = func(c context.Context, _ time.Duration) bool { cancel(); return false }
	_, err := sh.OpenRelease(ctx, "0.7.0", "bin")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != 1 {
		t.Fatalf("%d requests after cancel", n.Load())
	}
}

func TestShipperOpenReleaseRevoked(t *testing.T) {
	f := releaseFixture(t, &fakeStore{})
	sh := shipperFor(t, f, customServer(t, f, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "revoked", 403) }))
	if _, err := sh.OpenRelease(context.Background(), "0.7.0", "bin"); !errors.Is(err, ErrRevoked) {
		t.Fatalf("err = %v", err)
	}
}

func TestShipperReleaseClientHasLongTimeout(t *testing.T) {
	f := releaseFixture(t, &fakeStore{})
	sh := shipperFor(t, f, "")
	if sh.releaseClient.Timeout != 15*time.Minute || sh.client.Timeout != 60*time.Second {
		t.Fatalf("release %s, normal %s", sh.releaseClient.Timeout, sh.client.Timeout)
	}
}

func TestShipperOpenChannelDistinguishesOldMaster(t *testing.T) {
	f := releaseFixture(t, &fakeStore{files: map[string][]byte{}})
	ctx := context.Background()
	if _, err := shipperFor(t, f, "").OpenChannel(ctx, "stable.json"); !errors.Is(err, ErrReleaseNotFound) || errors.Is(err, ErrNoRelay) {
		t.Fatalf("a master with no such pointer: %v", err)
	}
	old := shipperFor(t, f, customServer(t, f, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	if _, err := old.OpenChannel(ctx, "stable.json"); !errors.Is(err, ErrNoRelay) || err.Error() != "master does not relay channel pointers" {
		t.Fatalf("a master without the channel route: %v", err)
	}
}
