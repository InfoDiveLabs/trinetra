package fleet

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type bytesCloser struct{ *bytes.Reader }

func (bytesCloser) Close() error { return nil }

type fakeStore struct {
	files map[string][]byte
	open  func(rc io.ReadSeekCloser) io.ReadSeekCloser
	asked []string
	mu    sync.Mutex
}

func (s *fakeStore) wrap(b []byte) io.ReadSeekCloser {
	var rc io.ReadSeekCloser = bytesCloser{bytes.NewReader(b)}
	if s.open != nil {
		rc = s.open(rc)
	}
	return rc
}

func (s *fakeStore) OpenRelease(version, name string) (io.ReadSeekCloser, time.Time, error) {
	s.mu.Lock()
	s.asked = append(s.asked, version+"/"+name)
	s.mu.Unlock()
	b, ok := s.files[version+"/"+name]
	if !ok {
		return nil, time.Time{}, fmt.Errorf("%w: nope", fs.ErrNotExist)
	}
	return s.wrap(b), time.Unix(1_700_000_000, 0), nil
}

func (s *fakeStore) OpenChannel(name string) (io.ReadSeekCloser, time.Time, error) {
	b, ok := s.files["channel/"+name]
	if !ok {
		return nil, time.Time{}, fmt.Errorf("%w: nope", fs.ErrNotExist)
	}
	return s.wrap(b), time.Unix(1_700_000_000, 0), nil
}

func releaseFixture(t *testing.T, st ReleaseStore) *masterFixture {
	t.Helper()
	return newMasterFixture(t, func(c *MasterConfig) { c.Releases = st })
}

func get(t *testing.T, c *http.Client, url string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestReleaseRequiresClientCert(t *testing.T) {
	f := releaseFixture(t, &fakeStore{files: map[string][]byte{"0.7.0/manifest.json": []byte("{}")}})
	for _, p := range []string{PathRelease + "0.7.0/manifest.json", PathChannel + "stable.json"} {
		resp := get(t, clientFor(t, f.pin, nil), f.srv.URL+p)
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("%s: status %d, want 401", p, resp.StatusCode)
		}
	}
}

func TestReleaseRejectsRevokedNode(t *testing.T) {
	f := releaseFixture(t, &fakeStore{files: map[string][]byte{"0.7.0/manifest.json": []byte("{}")}})
	id, c := f.join(t, nil)
	f.reg.Update(id, func(n *Node) error { n.Revoked = true; return nil })
	resp := get(t, c, f.srv.URL+PathRelease+"0.7.0/manifest.json")
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
}

func TestReleaseWithoutStoreIs404(t *testing.T) {
	f := newMasterFixture(t)
	_, c := f.join(t, nil)
	for _, p := range []string{PathRelease + "0.7.0/manifest.json", PathChannel + "stable.json"} {
		resp := get(t, c, f.srv.URL+p)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestReleaseServesAndMapsMissingTo404(t *testing.T) {
	st := &fakeStore{files: map[string][]byte{
		"0.7.0/manifest.json": []byte(`{"v":1}`),
		"channel/stable.json": []byte(`{"c":1}`),
	}}
	f := releaseFixture(t, st)
	_, c := f.join(t, nil)

	resp := get(t, c, f.srv.URL+PathRelease+"0.7.0/manifest.json")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != `{"v":1}` {
		t.Fatalf("status %d body %q", resp.StatusCode, b)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("nosniff missing")
	}
	resp = get(t, c, f.srv.URL+PathChannel+"stable.json")
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != `{"c":1}` {
		t.Fatalf("channel status %d body %q", resp.StatusCode, b)
	}
	for _, p := range []string{PathRelease + "0.7.0/unknown", PathRelease + "9.9.9/manifest.json", PathChannel + "beta.json"} {
		resp := get(t, c, f.srv.URL+p)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestReleaseTraversalNeverReachesTheStoreWithSeparators(t *testing.T) {
	st := &fakeStore{files: map[string][]byte{"0.7.0/manifest.json": []byte("{}")}}
	f := releaseFixture(t, st)
	_, c := f.join(t, nil)
	for _, p := range []string{
		PathRelease + "0.7.0/..%2f..%2fsecret",
		PathRelease + "..%2f..%2fetc/passwd",
		PathRelease + "0.7.0/%2e%2e%2fsecret",
		PathRelease + "0.7.0/a%5cb",
		PathRelease + "0.7.0/../../secret",
		PathRelease + "0.7.0/",
		PathRelease + "0.7.0",
		PathChannel + "..%2fsecret",
		PathChannel + "a/b",
	} {
		resp := get(t, c, f.srv.URL+p)
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Errorf("%s served", p)
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, a := range st.asked {
		parts := strings.Split(a, "/")
		if len(parts) != 2 || strings.Contains(a, "..") || strings.Contains(a, `\`) {
			t.Errorf("store was asked for %q", a)
		}
	}
}

func TestReleaseRangeRequest(t *testing.T) {
	st := &fakeStore{files: map[string][]byte{"0.7.0/bin": []byte("0123456789")}}
	f := releaseFixture(t, st)
	_, c := f.join(t, nil)
	resp := get(t, c, f.srv.URL+PathRelease+"0.7.0/bin", "Range", "bytes=4-")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || string(b) != "456789" {
		t.Fatalf("status %d body %q", resp.StatusCode, b)
	}
}

type gatedReader struct {
	io.ReadSeekCloser
	gate    chan struct{}
	started chan struct{}
	once    sync.Once
}

func (g *gatedReader) Read(p []byte) (int, error) {
	g.once.Do(func() { g.started <- struct{}{} })
	<-g.gate
	return g.ReadSeekCloser.Read(p)
}

func TestReleaseConcurrentDownloadsLimited(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	st := &fakeStore{files: map[string][]byte{"0.7.0/bin": []byte("payload")}}
	st.open = func(rc io.ReadSeekCloser) io.ReadSeekCloser {
		return &gatedReader{ReadSeekCloser: rc, gate: gate, started: started}
	}
	f := releaseFixture(t, st)
	_, c := f.join(t, nil)

	var wg sync.WaitGroup
	for i := 0; i < maxReleaseDownloads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := get(t, c, f.srv.URL+PathRelease+"0.7.0/bin")
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("download status %d", resp.StatusCode)
			}
		}()
	}
	for i := 0; i < maxReleaseDownloads; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("downloads did not start")
		}
	}
	resp := get(t, c, f.srv.URL+PathRelease+"0.7.0/bin")
	resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "15" {
		t.Fatalf("status %d retry-after %q, want 503/15", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	close(gate)
	wg.Wait()
	resp = get(t, c, f.srv.URL+PathRelease+"0.7.0/bin")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("slot not released: %d", resp.StatusCode)
	}
}

type slowReader struct {
	io.ReadSeekCloser
	delay time.Duration
}

func (s slowReader) Read(p []byte) (int, error) {
	if len(p) > 4 {
		p = p[:4]
	}
	time.Sleep(s.delay)
	return s.ReadSeekCloser.Read(p)
}

func TestReleaseSlowDownloadOutlivesServerWriteTimeout(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 16)
	st := &fakeStore{files: map[string][]byte{"0.7.0/bin": payload}}
	st.open = func(rc io.ReadSeekCloser) io.ReadSeekCloser { return slowReader{rc, 150 * time.Millisecond} }
	ca, leaf := newTestPKI(t)
	dir := t.TempDir()
	reg, _ := OpenRegistry(dir + "/registry.json")
	toks, _ := OpenTokens(dir + "/tokens.json")
	m := NewMaster(MasterConfig{CA: ca, Leaf: leaf, Registry: reg, Tokens: toks, Sink: newFakeSink(), Releases: st})
	srv := httptest.NewUnstartedServer(m.Handler())
	srv.TLS = ServerTLS(leaf, ca.Cert)
	srv.Config.WriteTimeout = 250 * time.Millisecond
	srv.StartTLS()
	t.Cleanup(srv.Close)
	f := &masterFixture{ca: ca, reg: reg, toks: toks, sink: newFakeSink(), srv: srv, pin: SPKIPin(ca.Cert)}
	_, c := f.join(t, nil)

	start := time.Now()
	resp := get(t, c, srv.URL+PathRelease+"0.7.0/bin")
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("download cut off after %s: %v (%d bytes)", time.Since(start), err, len(b))
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Fatal("the download was not slower than the write timeout; the test proves nothing")
	}
}
