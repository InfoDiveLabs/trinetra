package fleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const releaseClientTimeout = 15 * time.Minute

// ErrReleaseNotFound means the master does not have the requested release file or channel pointer.
var ErrReleaseNotFound = errors.New("fleet: master does not have this release file")

// ErrNoRelay means the master has no channel pointer route at all: it predates fleet rollouts
// or has no release store.
var ErrNoRelay = errors.New("master does not relay channel pointers")

// OpenRelease streams one file of a release the master has cached. The caller must verify
// what it reads; the master is transport only. A busy master (503) is retried until ctx ends.
func (s *Shipper) OpenRelease(ctx context.Context, version, name string) (io.ReadCloser, error) {
	if !validSegment(version) || !validSegment(name) {
		return nil, fmt.Errorf("fleet: bad release path %q/%q", version, name)
	}
	return s.openAsset(ctx, PathRelease+url.PathEscape(version)+"/"+url.PathEscape(name))
}

// OpenChannel streams a channel pointer or its signature the master relays.
func (s *Shipper) OpenChannel(ctx context.Context, name string) (io.ReadCloser, error) {
	if !validSegment(name) {
		return nil, fmt.Errorf("fleet: bad channel path %q", name)
	}
	return s.openAsset(ctx, PathChannel+url.PathEscape(name))
}

func (s *Shipper) openAsset(ctx context.Context, path string) (io.ReadCloser, error) {
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.MasterURL+path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := s.releaseClient.Do(req)
		if err != nil {
			return nil, err
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			return resp.Body, nil
		case resp.StatusCode == http.StatusServiceUnavailable:
			wait := retryAfter(resp)
			resp.Body.Close()
			if !s.sleep(ctx, wait) {
				return nil, ctx.Err()
			}
			continue
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusNotFound:
			if strings.HasPrefix(path, PathChannel) && resp.Header.Get(HeaderReleaseMiss) == "" {
				return nil, ErrNoRelay
			}
			return nil, ErrReleaseNotFound
		case http.StatusForbidden:
			return nil, ErrRevoked
		}
		return nil, fmt.Errorf("fleet: master returned %d for %s", resp.StatusCode, path)
	}
}

func retryAfter(resp *http.Response) time.Duration {
	secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || secs < 1 {
		secs = 15
	}
	return min(time.Duration(secs)*time.Second, time.Minute)
}
