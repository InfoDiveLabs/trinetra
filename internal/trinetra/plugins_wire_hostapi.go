package trinetra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// pluginAlertBook is the live plugin alert store consulted by the inproc core API.
var pluginAlertBook atomic.Pointer[pluginhost.AlertBook]

func alertFromPlugin(a pluginhost.AlertOut) Alert {
	sev, err := ParseSeverity(a.Severity)
	if err != nil {
		sev = SevWarning
	}
	return Alert{Key: a.Key, Title: a.Title, Body: a.Body, Severity: sev, Kind: a.Kind, Source: a.Source, Time: a.Time}
}

// pluginActionAudit refuses every write until wireRuntime opens the audit log, so an unaudited action never runs.
var pluginActionAudit = auditNotOpen

func auditNotOpen(plugin.AuditEntry) error { return errors.New("the plugin audit log is not open") }

type daemonErrorJournal struct{}

func (daemonErrorJournal) Write(r errlog.Record) { daemonJournal.Write(r) }

func (daemonErrorJournal) Groups(q errlog.Query) ([]errlog.Group, error) {
	a := sharedErrorsAPI(daemonJournal)
	if a == nil {
		return nil, protocol.ErrUnavailable
	}
	return a.Groups(q)
}

func (daemonErrorJournal) Get(errID string) (errlog.Detail, bool, error) {
	a := sharedErrorsAPI(daemonJournal)
	if a == nil {
		return errlog.Detail{}, false, protocol.ErrUnavailable
	}
	d, err := a.Get(errID)
	if errors.Is(err, core.ErrNotFound) {
		return errlog.Detail{}, false, nil
	}
	return d, err == nil, err
}

var sharedErrors struct {
	sync.Mutex
	j *errlog.Journal
	a *errorsAPI
}

func sharedErrorsAPI(j *errlog.Journal) *errorsAPI {
	if j.Dir() == "" {
		return nil
	}
	sharedErrors.Lock()
	defer sharedErrors.Unlock()
	if sharedErrors.j != j {
		host, _ := os.Hostname()
		sharedErrors.j, sharedErrors.a = j, newErrorsAPI(j, host, time.Now)
	}
	return sharedErrors.a
}

func wireHost(d *pluginDeps) {
	nodeID := protocol.SelfNodeID
	var fleetFn func() core.FleetAPI
	var nodeAPI func(string) (core.API, error)
	if d.fleet != nil {
		if d.fleet.nodeID != "" {
			nodeID = d.fleet.nodeID
		}
		fleetFn = d.fleet.Fleet
		nodeAPI = d.fleet.Node
	}
	var submit func(int64, map[string]float64) bool
	if d.submitSeries != nil {
		submit = func(ts int64, ms map[string]float64) bool { return d.submitSeries(ts, MetricSet(ms)) }
	}
	own, ownMsg := detectOwnContainer()
	d.log.Infof("plugins: %s", ownMsg)
	svc, err := pluginhost.NewService(pluginhost.ServiceDeps{
		StateDir:  d.stateDir,
		Inventory: func() plugin.Inventory { return d.inventory },
		Core:      d.self,
		Caps:      lazyCaps{d},
		Catalog:   func() capability.Catalog { return catalogOf(d.registry) },
		Fleet:     fleetFn,
		NodeAPI:   nodeAPI,
		NodeID:    nodeID,
		NodeName: func() string {
			if d.getCfg == nil || d.getCfg() == nil {
				return ""
			}
			return d.getCfg().ServerName()
		},
		CoreVersion: d.coreVersion,
		Isolation:   func() string { return string(currentIsolation(d).Tier) },
		Submit:      submit,
		Deliver: func(a pluginhost.AlertOut) {
			if d.deliverAlert != nil {
				d.deliverAlert(alertFromPlugin(a))
			}
		},
		Report: func(a pluginhost.AlertOut) {
			if d.deliverReport != nil {
				d.deliverReport(alertFromPlugin(a))
			}
		},
		Log:    d.log,
		Errors: daemonErrorJournal{},
		Now:    d.now,

		LogRoots: func() []string { return pluginHostPolicy(d).LogRoots },
		ControlDeny: func() []string {
			if d.getCfg == nil || d.getCfg() == nil {
				return nil
			}
			return d.getCfg().PluginsControlDeny()
		},
		Audit: func(e plugin.AuditEntry) error { return pluginActionAudit(e) },
		Own:   func() pluginhost.Own { return own },

		ProbeRun: runHostProbe, ProbeRead: readHostProbeFile,
		DockerPrefix: func() []string { return dockerPrefix(d.docker) },
		ContainerDetails: func(ctx context.Context) ([]pluginhost.ContainerDetail, error) {
			return d.docker.details(ctxExec{ctx})
		},
		ContainerResolve: func(ctx context.Context, name string) (pluginhost.ContainerFacts, string, bool, error) {
			return d.docker.resolve(cancelExec{ctx}, name)
		},
		ContainerExec: func(ctx context.Context, verb string, timeoutS int, id string) ([]byte, error) {
			return d.docker.control(cancelExec{ctx}, verb, timeoutS, id)
		},
		ContainerVerify: func(ctx context.Context, id, name string) error {
			return d.docker.verify(cancelExec{ctx}, id, name)
		},
		DockerPrune: func(ctx context.Context, what string, out io.Writer) error {
			return d.docker.prune(cancelExec{ctx}, what, out)
		},
		ComposeProject: func(ctx context.Context, name string) (pluginhost.ComposeProject, error) {
			if err := d.docker.composeAvailable(cancelExec{ctx}); err != nil {
				return pluginhost.ComposeProject{}, err
			}
			return d.docker.composeProject(cancelExec{ctx}, name)
		},
		ComposeCheck: func(p pluginhost.ComposeProject) error { return composeCheck(p, 0) },
		ComposeRun: func(ctx context.Context, p pluginhost.ComposeProject, step string, out io.Writer) error {
			return d.docker.composeRun(combinedExec{ctx}, p, step, out)
		},
	})
	if err != nil {
		d.log.Errorf("plugins: host API unavailable: %v", err)
		return
	}
	d.hostReg = svc
	var deliverer pluginDeliverer = svc.Caller
	pluginDelivery.Store(&deliverer)
	d.ui = svc.UI
	pluginAlertBook.Store(svc.Alerts)
	d.starts = append(d.starts, func() {
		if d.hostDir == "" {
			return
		}
		if pluginIsRoot() && currentIsolation(d).Tier != pluginrt.TierSystemd {
			if err := pluginEnsureUser(); err != nil {
				d.log.Errorf("plugins: %v", err)
			}
		}
		if err := svc.Listen(d.hostDir); err != nil {
			d.log.Errorf("plugins: host socket: %v", err)
		}
	})
	d.stops = append(d.stops, func() {
		_ = svc.Close()
		pluginAlertBook.CompareAndSwap(svc.Alerts, nil)
		pluginDelivery.CompareAndSwap(&deliverer, nil)
	})
}

// lazyCaps resolves through the Manager, which is wired after the host.
type lazyCaps struct{ d *pluginDeps }

func (l lazyCaps) Resolve(consumer, ref string) (capability.Bound, error) {
	if l.d.caps == nil {
		return capability.Bound{}, protocol.ErrUnavailable
	}
	return l.d.caps.Resolve(consumer, ref)
}

const probePath = "/usr/sbin:/usr/bin:/sbin:/bin"

type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func probeLookPath(name string) (string, error) {
	for _, dir := range filepath.SplitList(probePath) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fs.ErrNotExist
}

// runHostProbe runs argv with a fixed environment and empty stdin in its own process group, keeping at most max bytes of output.
func runHostProbe(ctx context.Context, argv []string, max int) ([]byte, int, error) {
	bin, err := probeLookPath(argv[0])
	if err != nil {
		return nil, 0, err
	}
	w := &capWriter{max: max}
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C", "PATH=" + probePath}
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return w.buf.Bytes(), ee.ExitCode(), nil
	}
	return w.buf.Bytes(), 0, err
}

// readHostProbeFile reads at most max bytes of the regular file at path, refusing a final symlink and giving up when ctx ends.
func readHostProbeFile(ctx context.Context, path string, max int) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("not a regular file")
	}
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	safego.Once("plugins:probe", func(context.Context) {
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, int64(max)))
		ch <- result{b, err}
	})
	select {
	case r := <-ch:
		return r.b, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ctxExec runs each command under the time left on ctx and returns its stdout only.
type ctxExec struct{ ctx context.Context }

func (e ctxExec) Run(name string, args ...string) ([]byte, error) {
	d := execTimeout
	if dl, ok := e.ctx.Deadline(); ok {
		d = time.Until(dl)
	}
	if d <= 0 {
		return nil, context.DeadlineExceeded
	}
	return runStdout(d, name, args...)
}

// cancelExec runs each command until ctx ends and returns its stdout only.
type cancelExec struct{ ctx context.Context }

func (e cancelExec) Run(name string, args ...string) ([]byte, error) {
	return runStdoutCtx(e.ctx, name, args...)
}

// combinedExec runs each command until ctx ends and returns the last 64 KiB of its stdout and stderr together; a failure's error ends with the output's last line.
type combinedExec struct{ ctx context.Context }

func (e combinedExec) Run(name string, args ...string) ([]byte, error) {
	cmd, k := killableCmd(e.ctx, name, args...)
	var mu sync.Mutex
	var out lastBytes
	so, se := &tailWriter{max: traceTail}, &tailWriter{max: traceTail}
	cmd.Stdout, cmd.Stderr = lockedWriter{&mu, &out, so}, lockedWriter{&mu, &out, se}
	rec, err := runKillable(e.ctx, cmd, k)
	rec.Stdout, rec.Stderr = so.String(), se.String()
	pluginhost.ExecTraceOf(e.ctx).Set(rec)
	b := out.b[max(0, len(out.b)-keepOutput):]
	if t := bytes.TrimSpace(b); err != nil && len(t) > 0 {
		err = fmt.Errorf("%w: %s", err, t[bytes.LastIndexByte(t, '\n')+1:])
	}
	return b, err
}

const keepOutput = 64 << 10

type lockedWriter struct {
	mu   *sync.Mutex
	out  *lastBytes
	tail *tailWriter
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.out.Write(p)
	return w.tail.Write(p)
}

type lastBytes struct{ b []byte }

func (l *lastBytes) Write(p []byte) (int, error) {
	if l.b = append(l.b, p...); len(l.b) > 2*keepOutput {
		l.b = append(l.b[:0], l.b[len(l.b)-keepOutput:]...)
	}
	return len(p), nil
}

func dockerPrefix(da dockerAccess) []string {
	switch {
	case !da.available:
		return nil
	case da.sudo:
		return []string{"sudo", "-n", "docker"}
	}
	return []string{"docker"}
}
