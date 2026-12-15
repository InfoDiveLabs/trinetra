package pluginhost

import (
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

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// ErrProbeInstance is returned for an instance a probe does not list.
var ErrProbeInstance = protocol.ErrProbeInstance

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

var probeTable = []Probe{
	{Name: "docker.df", Argv: []string{"system", "df", "--format", "json"}, Docker: true, Timeout: 20 * time.Second, MaxOut: 1 << 20, Cache: time.Minute},
}

var probeIsRoot = func() bool { return os.Geteuid() == 0 }

// DockerDfArgv is the docker argv of the docker.df probe, without the docker prefix.
func DockerDfArgv() []string {
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == "docker.df" })
	if i < 0 {
		return nil
	}
	return slices.Clone(probeTable[i].Argv)
}

var (
	probeNameRE     = regexp.MustCompile(`^[a-z][a-z0-9.-]{2,40}$`)
	probeInstanceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:+-]{0,127}$`)
)

type probeCached struct {
	exp  time.Time
	resp protocol.ProbeResponse
}

type probeState struct {
	lim   logLimiter
	mu    sync.Mutex
	cache map[string]probeCached
}

func newProbeState() probeState {
	return probeState{lim: logLimiter{maxInflight: protocol.MaxProbeInflight, maxCalls: protocol.ProbeCallsPerMinute}, cache: map[string]probeCached{}}
}

func (s *probeState) cached(key string, ttl time.Duration, now time.Time, run func() (protocol.ProbeResponse, error)) (protocol.ProbeResponse, error) {
	s.mu.Lock()
	c, ok := s.cache[key]
	s.mu.Unlock()
	if ok && now.Before(c.exp) {
		return c.resp, nil
	}
	resp, err := run()
	if err != nil || ttl <= 0 {
		return resp, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.cache {
		if !now.Before(e.exp) {
			delete(s.cache, k)
		}
	}
	s.cache[key] = probeCached{now.Add(ttl), resp}
	return resp, nil
}

func (h *Host) probeFor(id string, r protocol.ProbeRequest) (Probe, error) {
	if err := h.need(id, protocol.MethodProbe); err != nil {
		return Probe{}, err
	}
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == r.Name })
	perm, mapped := protocol.ProbePerm[r.Name]
	if !probeNameRE.MatchString(r.Name) {
		return Probe{}, fmt.Errorf("%w: invalid probe name", protocol.ErrPermissionDenied)
	}
	if i < 0 || !mapped {
		return Probe{}, fmt.Errorf("%w: unknown probe %q", protocol.ErrPermissionDenied, r.Name)
	}
	if err := h.need(id, protocol.MethodProbe, perm); err != nil {
		return Probe{}, fmt.Errorf("%w: probe %s needs %s", protocol.ErrPermissionDenied, r.Name, perm)
	}
	return probeTable[i], nil
}

// Probe runs a compiled-in read-only probe for id and returns its capped output.
func (h *Host) Probe(id string, r protocol.ProbeRequest) (protocol.ProbeResponse, error) {
	p, err := h.probeFor(id, r)
	if err != nil {
		return protocol.ProbeResponse{}, err
	}
	now := h.d.Now()
	if !h.probes.lim.acquire(id) {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: too many probes in flight", protocol.ErrBusy)
	}
	defer h.probes.lim.release(id)
	if !h.probes.lim.call(id, now) {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: probes rate limited to %d calls a minute", protocol.ErrRateLimited, protocol.ProbeCallsPerMinute)
	}
	if r.Instance != "" && (p.Instances == nil || !probeInstanceRE.MatchString(r.Instance) || !slices.Contains(p.Instances(h.d), r.Instance)) {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: %s", ErrProbeInstance, p.Name)
	}
	if p.Root && !probeIsRoot() {
		return protocol.ProbeResponse{}, fmt.Errorf("%w: probe %s", protocol.ErrNeedsRoot, p.Name)
	}
	return h.probes.cached(p.Name+"\x00"+r.Instance, p.Cache, now, func() (protocol.ProbeResponse, error) { return h.runProbe(p, r.Instance) })
}

func (h *Host) runProbe(p Probe, instance string) (protocol.ProbeResponse, error) {
	max := p.MaxOut
	if max <= 0 {
		max = protocol.DefaultProbeOutput
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()
	var out []byte
	var exit int
	var err error
	name := p.File
	if p.File != "" {
		out, err = h.d.ProbeRead(ctx, p.File, max+1)
	} else {
		argv := slices.Clone(p.Argv)
		if instance != "" {
			argv = append(argv, "--", instance)
		}
		if name = argv[0]; p.Docker {
			name = "docker"
			pre := h.d.DockerPrefix()
			if len(pre) == 0 {
				return protocol.ProbeResponse{}, fmt.Errorf("%w: docker is not available on this host", protocol.ErrNotAvailable)
			}
			argv = append(slices.Clone(pre), argv...)
		}
		out, exit, err = h.d.ProbeRun(ctx, argv, max+1)
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return protocol.ProbeResponse{}, fmt.Errorf("%w: probe %s timed out", protocol.ErrDeadline, p.Name)
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return protocol.ProbeResponse{}, fmt.Errorf("%w: %s is not available on this host", protocol.ErrNotAvailable, name)
	default:
		return protocol.ProbeResponse{}, fmt.Errorf("probe %s failed", p.Name)
	}
	resp := protocol.ProbeResponse{ExitCode: exit, At: h.d.Now().Unix()}
	if resp.Truncated = len(out) > max; resp.Truncated {
		out = out[:max]
	}
	resp.Output = out
	return resp, nil
}
