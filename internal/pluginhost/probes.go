package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// ErrProbeInstance is returned for an instance a probe does not list.
var ErrProbeInstance = errors.New("probe: unknown instance")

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

var (
	probeNameRE     = regexp.MustCompile(`^[a-z][a-z0-9.-]{2,40}$`)
	probeInstanceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:+-]{0,127}$`)
	probeFileRoots  = []string{"/proc/", "/sys/", "/etc/", "/run/"}
	probeNoArgv0    = []string{"sh", "bash", "env", "sudo", "xargs"}
	probeDockerOK   = [][]string{{"ps"}, {"inspect"}, {"images"}, {"info"}, {"version"}, {"system", "df"}, {"stats", "--no-stream"},
		{"top"}, {"port"}, {"network", "ls"}, {"network", "inspect"}, {"volume", "ls"}, {"volume", "inspect"}}
)

func checkProbeRow(p Probe) error {
	if !probeNameRE.MatchString(p.Name) {
		return fmt.Errorf("name %q", p.Name)
	}
	if (len(p.Argv) == 0) == (p.File == "") {
		return errors.New("want exactly one of Argv and File")
	}
	if p.File != "" {
		if p.Docker || p.Instances != nil {
			return errors.New("a File row takes no Docker or Instances")
		}
		if !filepath.IsAbs(p.File) || filepath.Clean(p.File) != p.File || !slices.ContainsFunc(probeFileRoots, func(r string) bool { return strings.HasPrefix(p.File, r) }) {
			return fmt.Errorf("file %q", p.File)
		}
		return nil
	}
	if strings.Contains(p.Argv[0], "/") || slices.Contains(probeNoArgv0, p.Argv[0]) || slices.Contains(p.Argv, "--") {
		return fmt.Errorf("argv %q", p.Argv)
	}
	if p.Docker && !slices.ContainsFunc(probeDockerOK, func(a []string) bool { return slices.Equal(p.Argv[:min(len(a), len(p.Argv))], a) }) {
		return fmt.Errorf("docker argv %q is not on the read-only list", p.Argv)
	}
	return nil
}

type probeCached struct {
	exp  time.Time
	resp plugin.ProbeResponse
}

type probeState struct {
	lim   logLimiter
	mu    sync.Mutex
	cache map[string]probeCached
}

func newProbeState() probeState {
	return probeState{lim: logLimiter{maxInflight: plugin.MaxProbeInflight, maxCalls: plugin.ProbeCallsPerMinute}, cache: map[string]probeCached{}}
}

func (s *probeState) cached(key string, ttl time.Duration, now time.Time, run func() (plugin.ProbeResponse, error)) (plugin.ProbeResponse, error) {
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

func (h *Host) probeFor(id string, r plugin.ProbeRequest) (Probe, error) {
	if err := h.need(id, plugin.MethodProbe); err != nil {
		return Probe{}, err
	}
	i := slices.IndexFunc(probeTable, func(p Probe) bool { return p.Name == r.Name })
	perm, mapped := plugin.ProbePerm[r.Name]
	if !probeNameRE.MatchString(r.Name) {
		return Probe{}, fmt.Errorf("%w: invalid probe name", plugin.ErrPermissionDenied)
	}
	if i < 0 || !mapped {
		return Probe{}, fmt.Errorf("%w: unknown probe %q", plugin.ErrPermissionDenied, r.Name)
	}
	if err := h.need(id, plugin.MethodProbe, perm); err != nil {
		return Probe{}, fmt.Errorf("%w: probe %s needs %s", plugin.ErrPermissionDenied, r.Name, perm)
	}
	return probeTable[i], nil
}

// Probe runs a compiled-in read-only probe for id and returns its capped output.
func (h *Host) Probe(id string, r plugin.ProbeRequest) (plugin.ProbeResponse, error) {
	p, err := h.probeFor(id, r)
	if err != nil {
		return plugin.ProbeResponse{}, err
	}
	now := h.d.Now()
	if !h.probes.lim.acquire(id) {
		return plugin.ProbeResponse{}, fmt.Errorf("%w: too many probes in flight", plugin.ErrBusy)
	}
	defer h.probes.lim.release(id)
	if !h.probes.lim.call(id, now) {
		return plugin.ProbeResponse{}, fmt.Errorf("%w: probes rate limited to %d calls a minute", plugin.ErrRateLimited, plugin.ProbeCallsPerMinute)
	}
	if r.Instance != "" && (p.Instances == nil || !probeInstanceRE.MatchString(r.Instance) || !slices.Contains(p.Instances(h.d), r.Instance)) {
		return plugin.ProbeResponse{}, fmt.Errorf("%w: %s", ErrProbeInstance, p.Name)
	}
	if p.Root && !probeIsRoot() {
		return plugin.ProbeResponse{}, fmt.Errorf("%w: probe %s", plugin.ErrNeedsRoot, p.Name)
	}
	return h.probes.cached(p.Name+"\x00"+r.Instance, p.Cache, now, func() (plugin.ProbeResponse, error) { return h.runProbe(p, r.Instance) })
}

func (h *Host) runProbe(p Probe, instance string) (plugin.ProbeResponse, error) {
	max := p.MaxOut
	if max <= 0 {
		max = plugin.DefaultProbeOutput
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
				return plugin.ProbeResponse{}, fmt.Errorf("%w: docker is not available on this host", plugin.ErrNotAvailable)
			}
			argv = append(slices.Clone(pre), argv...)
		}
		out, exit, err = h.d.ProbeRun(ctx, argv, max+1)
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return plugin.ProbeResponse{}, fmt.Errorf("%w: probe %s timed out", plugin.ErrDeadline, p.Name)
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return plugin.ProbeResponse{}, fmt.Errorf("%w: %s is not available on this host", plugin.ErrNotAvailable, name)
	default:
		return plugin.ProbeResponse{}, fmt.Errorf("probe %s failed", p.Name)
	}
	resp := plugin.ProbeResponse{ExitCode: exit, At: h.d.Now().Unix()}
	if resp.Truncated = len(out) > max; resp.Truncated {
		out = out[:max]
	}
	resp.Output = out
	return resp, nil
}
