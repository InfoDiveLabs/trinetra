package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

const (
	probeMaxLines       = 5000
	probeDefaultTimeout = 10 * time.Second
	probeWindow         = time.Minute
)

// Probe is one compiled-in read-only host command or file.
type Probe struct {
	Name      string
	Argv      []string
	File      string
	Docker    bool
	Timeout   time.Duration
	MaxOut    int
	Cache     time.Duration
	Root      bool
	Instances func(d HostDeps) []string
}

var probeTable []Probe

var probeIsRoot = func() bool { return os.Geteuid() == 0 }

var probeInstanceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:+-]{0,127}$`)

type probeCached struct {
	at   time.Time
	resp plugin.ProbeResponse
}

type probeState struct {
	mu       sync.Mutex
	inflight map[string]int
	calls    map[string][]time.Time
	cache    map[string]probeCached
}

func (s *probeState) admit(id string, now time.Time) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight == nil {
		s.inflight, s.calls = map[string]int{}, map[string][]time.Time{}
	}
	if s.inflight[id] >= plugin.MaxProbeInflight {
		return nil, fmt.Errorf("%w: too many probes in flight", plugin.ErrBusy)
	}
	kept := s.calls[id][:0]
	for _, t := range s.calls[id] {
		if now.Sub(t) < probeWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) >= plugin.ProbeCallsPerMinute {
		s.calls[id] = kept
		return nil, fmt.Errorf("%w: probes rate limited to %d calls a minute", plugin.ErrRateLimited, plugin.ProbeCallsPerMinute)
	}
	s.calls[id] = append(kept, now)
	s.inflight[id]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.inflight[id]--; s.inflight[id] <= 0 {
			delete(s.inflight, id)
		}
	}, nil
}

func (s *probeState) cached(key string, ttl time.Duration, now time.Time) (plugin.ProbeResponse, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cache[key]
	if !ok || ttl <= 0 || now.Sub(c.at) >= ttl {
		return plugin.ProbeResponse{}, false
	}
	return c.resp, true
}

func (s *probeState) store(key string, resp plugin.ProbeResponse, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = map[string]probeCached{}
	}
	s.cache[key] = probeCached{now, resp}
}

func findProbe(name string) (Probe, bool) {
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == name })
	if i < 0 {
		return Probe{}, false
	}
	return probeTable[i], true
}

func (h *Host) probeTarget(id string, r plugin.ProbeRequest) (Probe, error) {
	if err := h.need(id, plugin.MethodProbe); err != nil {
		return Probe{}, err
	}
	p, ok := findProbe(r.Name)
	perm, mapped := plugin.ProbePerm[r.Name]
	if !ok || !mapped {
		return Probe{}, fmt.Errorf("%w: unknown probe %q", plugin.ErrPermissionDenied, r.Name)
	}
	if err := h.need(id, plugin.MethodProbe, perm); err != nil {
		return Probe{}, fmt.Errorf("%w: probe %s needs %s", plugin.ErrPermissionDenied, p.Name, perm)
	}
	if r.Instance != "" {
		if p.Instances == nil {
			return Probe{}, fmt.Errorf("probe %s takes no instance", p.Name)
		}
		if !probeInstanceRE.MatchString(r.Instance) || !slices.Contains(p.Instances(h.d), r.Instance) {
			return Probe{}, fmt.Errorf("probe %s: unknown instance", p.Name)
		}
	}
	if p.Root && !probeIsRoot() {
		return Probe{}, fmt.Errorf("%w: probe %s", plugin.ErrNeedsRoot, p.Name)
	}
	return p, nil
}

// Probe runs a compiled-in read-only probe for id and returns its capped output.
func (h *Host) Probe(id string, r plugin.ProbeRequest) (plugin.ProbeResponse, error) {
	p, err := h.probeTarget(id, r)
	if err != nil {
		return plugin.ProbeResponse{}, err
	}
	now := h.d.Now()
	release, err := h.probes.admit(id, now)
	if err != nil {
		return plugin.ProbeResponse{}, err
	}
	defer release()
	key := p.Name + "\x00" + r.Instance
	if resp, ok := h.probes.cached(key, p.Cache, now); ok {
		return resp, nil
	}
	resp, err := h.runProbe(p, r.Instance)
	if err != nil {
		return plugin.ProbeResponse{}, err
	}
	resp.At = h.d.Now().Unix()
	if p.Cache > 0 {
		h.probes.store(key, resp, h.d.Now())
	}
	return resp, nil
}

func (h *Host) runProbe(p Probe, instance string) (plugin.ProbeResponse, error) {
	max := p.MaxOut
	if max <= 0 {
		max = plugin.DefaultProbeOutput
	}
	max = min(max, plugin.MaxProbeOutput)
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = probeDefaultTimeout
	}
	timeout = min(timeout, plugin.MaxProbeTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	argv := slices.Clone(p.Argv)
	if instance != "" {
		argv = append(argv, "--", instance)
	}
	var out []byte
	var exit int
	var err error
	name := p.File
	switch {
	case p.File != "":
		if h.d.ProbeRead == nil {
			return plugin.ProbeResponse{}, plugin.ErrUnavailable
		}
		out, err = h.d.ProbeRead(p.File, max+1)
	case p.Docker:
		name = "docker"
		if h.d.DockerRun == nil {
			return plugin.ProbeResponse{}, plugin.ErrUnavailable
		}
		out, err = h.d.DockerRun(ctx, argv...)
		if err != nil && !errors.Is(err, plugin.ErrNotAvailable) && !errors.Is(err, context.DeadlineExceeded) && len(out) > 0 {
			exit, err = 1, nil
		}
	default:
		name = argv[0]
		if h.d.ProbeRun == nil {
			return plugin.ProbeResponse{}, plugin.ErrUnavailable
		}
		out, exit, err = h.d.ProbeRun(ctx, argv, max+1)
	}
	switch {
	case err == nil:
	case errors.Is(err, plugin.ErrNotAvailable), errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return plugin.ProbeResponse{}, fmt.Errorf("%w: %s is not available on this host", plugin.ErrNotAvailable, name)
	case errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil:
		return plugin.ProbeResponse{}, fmt.Errorf("%w: probe %s timed out", plugin.ErrDeadline, p.Name)
	default:
		return plugin.ProbeResponse{}, fmt.Errorf("probe %s failed", p.Name)
	}
	out, trunc := capProbe(out, max)
	return plugin.ProbeResponse{Output: out, Truncated: trunc, ExitCode: exit}, nil
}

func capProbe(out []byte, max int) ([]byte, bool) {
	trunc := false
	if len(out) > max {
		out, trunc = out[:max], true
	}
	n, at := 0, 0
	for {
		i := bytes.IndexByte(out[at:], '\n')
		if i < 0 {
			break
		}
		if n++; n > probeMaxLines {
			return out[:at], true
		}
		at += i + 1
	}
	return out, trunc
}
