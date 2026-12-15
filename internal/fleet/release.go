package fleet

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// HeaderReleaseMiss marks a 404 from a master that has the release routes but not the file,
// as opposed to one that lacks the routes.
const HeaderReleaseMiss = "X-Trinetra-Release-Miss"

const (
	maxReleaseDownloads = 4
	releaseRetryAfter   = "15"
)

// releaseWriteWindow bounds one release download; the server's own write timeout is far
// shorter than a binary needs on a slow link.
var releaseWriteWindow = 15 * time.Minute

// ReleaseStore is what the master serves releases from. Anything it does not serve, and
// every name it refuses, must wrap fs.ErrNotExist.
type ReleaseStore interface {
	OpenRelease(version, name string) (io.ReadSeekCloser, time.Time, error)
	OpenChannel(name string) (io.ReadSeekCloser, time.Time, error)
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func (m *Master) handleRelease(w http.ResponseWriter, r *http.Request, _ string) {
	if !validSegment(r.PathValue("version")) || !validSegment(r.PathValue("name")) {
		http.NotFound(w, r)
		return
	}
	m.serveRelease(w, r, func(st ReleaseStore) (io.ReadSeekCloser, time.Time, error) {
		return st.OpenRelease(r.PathValue("version"), r.PathValue("name"))
	}, r.PathValue("name"))
}

func (m *Master) handleChannel(w http.ResponseWriter, r *http.Request, _ string) {
	if !validSegment(r.PathValue("name")) {
		http.NotFound(w, r)
		return
	}
	m.serveRelease(w, r, func(st ReleaseStore) (io.ReadSeekCloser, time.Time, error) {
		return st.OpenChannel(r.PathValue("name"))
	}, r.PathValue("name"))
}

func (m *Master) serveRelease(w http.ResponseWriter, r *http.Request, open func(ReleaseStore) (io.ReadSeekCloser, time.Time, error), name string) {
	if m.cfg.Releases == nil {
		http.NotFound(w, r)
		return
	}
	select {
	case m.downloads <- struct{}{}:
		defer func() { <-m.downloads }()
	default:
		w.Header().Set("Retry-After", releaseRetryAfter)
		http.Error(w, "too many downloads", http.StatusServiceUnavailable)
		return
	}
	rc, mod, err := open(m.cfg.Releases)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			w.Header().Set(HeaderReleaseMiss, "1")
			http.NotFound(w, r)
			return
		}
		m.cfg.Log.Errorf("fleet: release store: %v", err)
		http.Error(w, "release unavailable", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(m.cfg.Now().Add(releaseWriteWindow))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, mod, rc)
}
