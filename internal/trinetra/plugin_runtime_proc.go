package trinetra

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	pluginUnitPollInterval = 2 * time.Second
	pluginSystemUser       = "trinetra-plugin"
)

// pluginSupervisor implements pluginrt.Supervisor with one companion per plugin.
type pluginSupervisor struct {
	d        *pluginDeps
	onFailed func(id, reason string, current func() bool)
	mu       sync.Mutex
	runs     map[string]*pluginRun
}

type pluginRun struct {
	stopCh   chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	mu       sync.Mutex
	restarts int
	up       bool
	last     supervisedProc
}

func (r *pluginRun) stop() {
	r.stopOnce.Do(func() { close(r.stopCh) })
	<-r.done
}

func (r *pluginRun) alive() bool {
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

var _ pluginrt.Supervisor = (*pluginSupervisor)(nil)

func newPluginSupervisor(d *pluginDeps, onFailed func(id, reason string, current func() bool)) *pluginSupervisor {
	return &pluginSupervisor{d: d, onFailed: onFailed, runs: map[string]*pluginRun{}}
}

func pluginLog(id string) errlog.Logger { return errlog.For("plugin:" + id) }

func (s *pluginSupervisor) clock() func() time.Time {
	if s.d != nil && s.d.now != nil {
		return s.d.now
	}
	return time.Now
}

// Start runs the plugin under a restarting companion, replacing any previous run.
func (s *pluginSupervisor) Start(rec plugin.Installed, binPath, token string) error {
	s.mu.Lock()
	old := s.runs[rec.ID]
	delete(s.runs, rec.ID)
	s.mu.Unlock()
	if old != nil {
		old.stop()
	}
	run := &pluginRun{stopCh: make(chan struct{}), done: make(chan struct{})}
	breaker := pluginrt.NewBreaker(s.clock())
	id := rec.ID
	log := pluginLog(id)
	crashed := func(cause error) bool {
		run.mu.Lock()
		run.restarts++
		run.up = false
		restarts, last := run.restarts, run.last
		run.last = nil
		run.mu.Unlock()
		journalPluginExit(rec, restarts, last, cause, run.stopCh)
		if !breaker.Crash() {
			return true
		}
		reason := fmt.Sprintf("crash loop: %d crashes in %d minutes", pluginrt.BreakerMaxCrashes, int(pluginrt.BreakerWindow/time.Minute))
		if cause != nil {
			reason += "; last error: " + cause.Error()
		}
		if s.d != nil && s.d.hostReg != nil {
			if rf := s.d.hostReg.HelloRefusal(id); errors.Is(rf, protocol.ErrOldSDK) {
				reason = "plugin was built with an older pluginsdk; update the plugin"
			} else if errors.Is(rf, protocol.ErrIncompatible) {
				reason = "host refused the plugin's hello: " + rf.Error()
			}
		}
		log.Errorf("plugin %s: %s", id, reason)
		if s.d != nil && s.d.deliverAlert != nil {
			s.d.deliverAlert(Alert{Key: "plugin." + id + ".crashloop", Severity: SevInfo, Kind: "fire", Source: "plugin",
				Title: fmt.Sprintf("Plugin %s stopped after repeated crashes; re-enable it to retry", rec.Manifest.Name),
				Body:  reason,
				Time:  s.clock()().Unix()})
		}
		s.failRun(id, run, reason)
		return false
	}
	spec := companionSpec{
		Name:    "plugin-" + id,
		Resolve: func() (string, error) { return verifyPluginBinary(rec, binPath) },
		Start: func(path string, _ []string) (supervisedProc, error) {
			if s.d != nil && s.d.hostReg != nil {
				s.d.hostReg.ResetHello(id)
			}
			p, err := pluginStartProc(rec, path, token)
			run.mu.Lock()
			run.last = nil
			if err == nil {
				run.up, run.last = true, p
			}
			run.mu.Unlock()
			return p, err
		},
		OnExit: func(exitErr error, _ time.Duration) bool { return crashed(exitErr) },
		OnStartFail: func(err error) bool {
			if errors.Is(err, errDaemonStopping) {
				log.Infof("plugin %s: %v", id, err)
				return false
			}
			if errors.Is(err, pluginrt.ErrHostPolicy) {
				log.Warnf("plugin %s: %v", id, err)
				s.failRun(id, run, pluginrt.PolicyReasonPrefix+err.Error())
				return false
			}
			if errors.Is(err, pluginrt.ErrNoIsolation) {
				reason := noIsolationReason(s.d)
				log.Warnf("plugin %s: %s", id, reason)
				s.failRun(id, run, reason)
				return false
			}
			return crashed(err)
		},
		Log:       log,
		QuietExit: true,
	}
	s.mu.Lock()
	s.runs[id] = run
	s.mu.Unlock()
	safego.Once("plugin:"+id, func(context.Context) { superviseCompanion(spec, run.stopCh, run.done) })
	return nil
}

// failRun reports run's failure; the callback can ask whether run is still the plugin's current run.
func (s *pluginSupervisor) failRun(id string, run *pluginRun, reason string) {
	if s.onFailed == nil {
		return
	}
	safego.Once("plugins:failed", func(context.Context) {
		s.onFailed(id, reason, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.runs[id] == run
		})
	})
}

// Stop stops the plugin and waits for its supervisor to exit.
func (s *pluginSupervisor) Stop(id string) error {
	s.mu.Lock()
	run := s.runs[id]
	delete(s.runs, id)
	s.mu.Unlock()
	if run != nil {
		run.stop()
	}
	return nil
}

// Running reports whether the plugin's supervisor is active and how many times it exited.
func (s *pluginSupervisor) Running(id string) (bool, int) {
	s.mu.Lock()
	run := s.runs[id]
	s.mu.Unlock()
	if run == nil {
		return false, 0
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.up && run.alive(), run.restarts
}

// verifyPluginBinary re-checks binPath against the manifest hash and ownership before every spawn.
func verifyPluginBinary(rec plugin.Installed, binPath string) (string, error) {
	b, ok := rec.Manifest.BinaryFor(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return "", fmt.Errorf("manifest has no binary for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	info, err := os.Lstat(binPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", binPath)
	}
	if err := verifyOwnerAndPerms(binPath, info, os.Geteuid()); err != nil {
		return "", err
	}
	sum, err := sha256File(binPath)
	if err != nil {
		return "", err
	}
	if sum != b.SHA256 {
		return "", fmt.Errorf("%s checksum mismatch (expected %s, got %s)", binPath, b.SHA256, sum)
	}
	return binPath, nil
}

// unitProc adapts a systemd unit to supervisedProc: Start = systemctl restart (an already-active unit would hold the previous daemon's token), Wait = poll `systemctl show -p ActiveState,Result` every 2s until inactive/failed, Kill = systemctl stop.
type unitProc struct {
	unit  string
	x     Exec
	sleep func(time.Duration)
	inv   string
}

func pluginUnitName(id string) string { return "trinetra-plugin@" + id + ".service" }

var shuttingDown atomic.Bool

// errDaemonStopping marks a start skipped because the daemon is going down; it is neither a crash nor a failure of the plugin.
var errDaemonStopping = errors.New("trinetra.service is stopping")

// markShuttingDown stops the supervisor from starting plugin units once daemon shutdown has begun.
func markShuttingDown() { shuttingDown.Store(true) }

// daemonUnitStopping reports whether trinetra.service is going down: shutdown began, the unit is deactivating or a stop job is queued. A plugin unit's BindsTo would otherwise pull a start job for it and cancel the stop.
func daemonUnitStopping(x Exec) bool {
	if shuttingDown.Load() {
		return true
	}
	if out, _ := x.Run("systemctl", "is-active", "trinetra.service"); strings.TrimSpace(string(out)) == "deactivating" {
		return true
	}
	out, _ := x.Run("systemctl", "list-jobs", "--no-legend")
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[1] == "trinetra.service" && (f[2] == "stop" || f[2] == "restart" || f[2] == "try-restart") {
			return true
		}
	}
	return false
}

func startUnitProc(x Exec, id string) (*unitProc, error) {
	u := pluginUnitName(id)
	if daemonUnitStopping(x) {
		return nil, fmt.Errorf("not starting %s: %w", u, errDaemonStopping)
	}
	_, _ = x.Run("systemctl", "reset-failed", u)
	if out, err := x.Run("systemctl", "restart", "--job-mode=fail", u); err != nil {
		return nil, fmt.Errorf("systemctl restart %s: %v: %s", u, err, strings.TrimSpace(string(out)))
	}
	return &unitProc{unit: u, x: x, sleep: time.Sleep}, nil
}

func (p *unitProc) Wait() error {
	for {
		p.sleep(pluginUnitPollInterval)
		out, err := p.x.Run("systemctl", "show", "-p", "ActiveState,Result,InvocationID", p.unit)
		if err != nil {
			return fmt.Errorf("systemctl show %s: %w", p.unit, err)
		}
		state, result := "", ""
		for _, line := range strings.Split(string(out), "\n") {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch k {
			case "ActiveState":
				state = v
			case "Result":
				result = v
			case "InvocationID":
				if invocationRE.MatchString(v) {
					p.inv = v
				}
			}
		}
		switch state {
		case "failed":
			return fmt.Errorf("unit %s failed (%s)", p.unit, result)
		case "inactive":
			if result == "" || result == "success" {
				return nil
			}
			return fmt.Errorf("unit %s exited (%s)", p.unit, result)
		}
	}
}

var invocationRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Tail returns the cleaned last lines the unit's last run wrote to the journal, or "" when journalctl fails.
func (p *unitProc) Tail() string {
	args := []string{"-u", p.unit}
	if p.inv != "" {
		args = append(args, "_SYSTEMD_INVOCATION_ID="+p.inv)
	}
	out, err := p.x.Run("journalctl", append(args, "-n", "40", "-o", "cat", "--no-pager")...)
	if err != nil {
		return ""
	}
	var t tailBuffer
	_, _ = t.Write(out)
	return t.Tail()
}

func (p *unitProc) Kill() error {
	_, err := p.x.Run("systemctl", "stop", p.unit)
	return err
}

// hasSystemd is the seam over /run/systemd/system existence.
var hasSystemd = func() bool {
	st, err := os.Stat("/run/systemd/system")
	return err == nil && st.IsDir()
}

// pluginExecutor runs the systemctl commands of the unit path.
var pluginExecutor Exec = osExec{}

// pluginStartProc is the seam: systemd present -> unit (writes drop-in, daemon-reload once per change); else exec `<self> plugin-exec <id>`; dev or non-root -> direct exec.
var pluginStartProc = defaultPluginStartProc

func defaultPluginStartProc(rec plugin.Installed, binPath, token string) (supervisedProc, error) {
	d := currentPluginDeps
	if d == nil {
		return nil, fmt.Errorf("plugin runtime is not wired")
	}
	if err := pluginrt.CheckHostPolicy(rec.GrantedScope, pluginHostPolicy(d)); err != nil {
		return nil, err
	}
	tokenPath := filepath.Join(d.stateDir, "plugins", rec.ID, plugin.TokenFileName)
	hostSock := filepath.Join(d.hostDir, "host.sock")
	switch currentIsolation(d).Tier {
	case pluginrt.TierSystemd:
		if err := writePluginUnitFn(pluginExecutor, rec, binPath, hostSock, tokenPath); err != nil {
			return nil, err
		}
		return startUnitProc(pluginExecutor, rec.ID)
	case pluginrt.TierNSRoot:
		return startProc(rec, binPath, hostSock, tokenPath, procJailRoot)
	case pluginrt.TierNSUser:
		return startProc(rec, binPath, hostSock, tokenPath, procJailUser)
	}
	if !pluginsAllowUnisolated(d) {
		return nil, pluginrt.ErrNoIsolation
	}
	return startUnisolated(rec, binPath, hostSock, tokenPath)
}

// pluginHostPolicy is the admin's plugin limits from the config, or the defaults.
func pluginHostPolicy(d *pluginDeps) pluginrt.HostPolicy {
	if d == nil {
		return pluginrt.DefaultHostPolicy
	}
	protected := []string{d.stateDir, d.libDir, d.hostDir}
	var c *config.Config
	if d.getCfg != nil {
		c = d.getCfg()
	}
	if c == nil {
		p := pluginrt.DefaultHostPolicy
		p.ProtectedDirs = protected
		return p
	}
	return pluginrt.HostPolicy{
		ProtectedDirs: protected,
		Ceiling:       pluginrt.Limits{MemoryMax: c.PluginsMaxMemory(), CPUQuota: c.PluginsMaxCPU(), TasksMax: c.PluginsMaxTasks()},
		LogRoots:      c.PluginsLogRoots(),
	}
}

// currentPluginDeps is set by wireRuntime so the default process starter can find paths.
var currentPluginDeps *pluginDeps

var (
	unitWriteMu       sync.Mutex
	writePluginUnitFn = writePluginUnit
	pluginDropInPath  = pluginrt.DropInPath
	pluginIsRoot      = func() bool { return os.Geteuid() == 0 }
)

func writePluginUnit(x Exec, rec plugin.Installed, binPath, hostSock, tokenPath string) error {
	unitWriteMu.Lock()
	defer unitWriteMu.Unlock()
	reload := false
	if cur, err := os.ReadFile(pluginTemplateUnitPath); err != nil || string(cur) != pluginrt.RenderTemplateUnit() {
		if err := os.MkdirAll(filepath.Dir(pluginTemplateUnitPath), 0o755); err != nil {
			return err
		}
		if err := update.WriteFileAtomic(pluginTemplateUnitPath, []byte(pluginrt.RenderTemplateUnit()), 0o644); err != nil {
			return err
		}
		reload = true
	}
	filterSelf := ""
	if currentIsolation(currentPluginDeps).BindFilter {
		var err error
		if filterSelf, err = os.Executable(); err != nil {
			return fmt.Errorf("bind restriction could not be applied: %w", err)
		}
	}
	body := pluginrt.RenderDropIn(rec.ID, binPath, hostSock, tokenPath, rec.Granted, pluginrt.EffectiveLimits(rec.Granted, rec.GrantedScope), pluginHostPolicy(currentPluginDeps).LogRoots, filterSelf)
	if body == "" {
		return fmt.Errorf("plugin %q has an invalid id or the unit cannot be rendered", rec.ID)
	}
	path := pluginDropInPath(rec.ID)
	if cur, err := os.ReadFile(path); err != nil || string(cur) != body {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := update.WriteFileAtomic(path, []byte(body), 0o644); err != nil {
			return err
		}
		reload = true
	}
	if reload {
		if out, err := x.Run("systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

var (
	pluginPrepareRuntimeDir = prepareRuntimeDir
	pluginEnsureUser        = ensurePluginUser
)

func prepareRuntimeDir(id string, chownToPluginUser bool) error {
	dir := filepath.Dir(pluginrt.PluginSocketPath(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(pluginrt.SocketRoot, 0o711); err != nil {
		return err
	}
	if chownToPluginUser {
		u, err := user.Lookup(pluginSystemUser)
		if err != nil {
			return err
		}
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		if err := os.Chown(dir, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

type procMode int

const (
	procUnisolated procMode = iota
	procJailRoot
	procJailUser
)

func startProc(rec plugin.Installed, binPath, hostSock, tokenPath string, mode procMode) (proc supervisedProc, startErr error) {
	if err := pluginPrepareRuntimeDir(rec.ID, false); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	var jail *pluginsandbox.Spec
	var tail *tailBuffer
	limFlush := func() {}
	if mode != procUnisolated || pluginIsRoot() {
		var c *exec.Cmd
		var sp pluginsandbox.Spec
		var err error
		if mode == procUnisolated {
			c, sp, err = unisolatedRootCommand(rec, binPath, hostSock, tokenPath)
		} else {
			c, sp, err = jailCommand(rec, binPath, hostSock, tokenPath, mode == procJailUser)
		}
		if err != nil {
			return nil, err
		}
		cmd, jail = c, &sp
		defer func() {
			if serr := pluginsandbox.Started(cmd); serr != nil && startErr == nil {
				_ = cmd.Wait()
				pluginsandbox.Cleanup(sp)
				proc, startErr = nil, serr
			}
		}()
		log := pluginLog(rec.ID)
		if !pluginsandbox.CgroupApplied(cmd) {
			log.Warnf("plugin %s: running without cgroup limits (rlimits only)", rec.ID)
		}
		limFlush, tail = wirePluginOutput(cmd, rec.ID, log)
	} else {
		dataDir, err := unprivilegedPluginDataDir(tokenPath)
		if err != nil {
			return nil, err
		}
		if cmd, err = unisolatedUserCommand(binPath); err != nil {
			return nil, err
		}
		cmd.Env = pluginEnv(rec.ID, hostSock, tokenPath, dataDir)
		setParentDeathSignal(cmd)
		tail = &tailBuffer{}
		cmd.Stdout, cmd.Stderr = io.MultiWriter(lenient{os.Stdout}, tail), io.MultiWriter(lenient{os.Stderr}, tail)
		cmd.WaitDelay = pluginWaitDelay
	}
	if err := cmd.Start(); err != nil {
		if jail != nil {
			pluginsandbox.Cleanup(*jail)
		}
		return nil, err
	}
	if jail != nil {
		return &jailProc{execProc: execProc{cmd: cmd, tail: tail}, spec: *jail, flush: limFlush}, nil
	}
	return &execProc{cmd: cmd, tail: tail}, nil
}

// pluginWaitDelay bounds how long Wait waits for the output pipes after the plugin exits, since a grandchild may still hold them.
var pluginWaitDelay = 5 * time.Second

// wirePluginOutput sends the plugin's stdout and stderr through the rate-limited line logger and a shared tail, and returns the flush to call once the process has exited.
func wirePluginOutput(cmd *exec.Cmd, id string, log errlog.Logger) (flush func(), tail *tailBuffer) {
	prefix := "plugin " + id + ": "
	lim := &logLimiter{now: time.Now}
	tail = &tailBuffer{}
	cmd.Stdout = io.MultiWriter(&lineLogger{log: log, prefix: prefix, lim: lim}, tail)
	cmd.Stderr = io.MultiWriter(&lineLogger{log: log, prefix: prefix, lim: lim}, tail)
	cmd.WaitDelay = pluginWaitDelay
	return func() { lim.flush(log, prefix) }, tail
}

const tailMax = 4096

// pluginTailWait bounds how long a crash waits for the plugin's output tail.
var pluginTailWait = 2 * time.Second

type outputTailer interface{ Tail() string }

// lenient passes writes to w and never fails, so a broken daemon stdout cannot stop a plugin's output copy.
type lenient struct{ w io.Writer }

func (l lenient) Write(b []byte) (int, error) {
	_, _ = l.w.Write(b)
	return len(b), nil
}

// tailBuffer is an io.Writer that keeps the last max bytes (tailMax when zero) written to it.
type tailBuffer struct {
	max  int
	mu   sync.Mutex
	buf  []byte
	pos  int
	full bool
	cut  bool
}

func (t *tailBuffer) Write(b []byte) (int, error) {
	n := len(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.buf == nil {
		t.buf = make([]byte, cmp.Or(t.max, tailMax))
	}
	if n > len(t.buf) {
		b, t.cut = b[n-len(t.buf):], true
	}
	for len(b) > 0 {
		t.cut = t.cut || t.full
		c := copy(t.buf[t.pos:], b)
		b = b[c:]
		if t.pos += c; t.pos == len(t.buf) {
			t.pos, t.full = 0, true
		}
	}
	return n, nil
}

func (t *tailBuffer) String() string { return string(t.Bytes()) }

// Bytes returns a copy of the kept bytes, oldest first.
func (t *tailBuffer) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.full {
		return append([]byte(nil), t.buf[:t.pos]...)
	}
	return append(append([]byte(nil), t.buf[t.pos:]...), t.buf[:t.pos]...)
}

// Tail returns the kept output, minus a first line cut by the ring, with escape sequences and control characters removed and secrets redacted.
func (t *tailBuffer) Tail() string {
	if t == nil {
		return ""
	}
	s := string(t.Bytes())
	t.mu.Lock()
	cut := t.cut
	t.mu.Unlock()
	if cut {
		_, s, _ = strings.Cut(s, "\n")
	}
	lines := strings.Split(stripEscapes(s), "\n")
	for i, l := range lines {
		lines[i] = sanitizeLogLine([]byte(l))
	}
	return errlog.RedactSecrets(strings.TrimRight(strings.Join(lines, "\n"), "\n"))
}

func stripEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x9b:
			i = skipCSI(s, i+n)
		case r == 0x9d:
			i = skipOSC(s, i+n)
		case r == 0x1b && i+1 < len(s) && s[i+1] == '[':
			i = skipCSI(s, i+2)
		case r == 0x1b && i+1 < len(s) && s[i+1] == ']':
			i = skipOSC(s, i+2)
		case r == 0x1b && i+1 < len(s) && s[i+1] >= 0x20 && s[i+1] < 0x30:
			i += 2
			if i < len(s) && s[i] >= 0x30 && s[i] < 0x7f {
				i++
			}
		case r == 0x1b:
			i += n
			if i < len(s) && s[i] >= 0x30 && s[i] < 0x7f {
				i++
			}
		default:
			b.WriteString(s[i : i+n])
			i += n
		}
	}
	return b.String()
}

func skipCSI(s string, i int) int {
	for i < len(s) && s[i] >= 0x20 {
		c := s[i]
		i++
		if c >= 0x40 && c <= 0x7e {
			break
		}
	}
	return i
}

func skipOSC(s string, i int) int {
	for i < len(s) && s[i] != '\n' {
		if s[i] == 0x07 {
			return i + 1
		}
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2
		}
		i++
	}
	return i
}

// collectTail returns p's output tail, giving up after pluginTailWait or when stop closes.
func collectTail(p supervisedProc, stop <-chan struct{}) string {
	t, ok := p.(outputTailer)
	if !ok || p == nil {
		return ""
	}
	ch := make(chan string, 1)
	safego.Once("plugins:tail", func(context.Context) { ch <- t.Tail() })
	timer := time.NewTimer(pluginTailWait)
	defer timer.Stop()
	select {
	case s := <-ch:
		return s
	case <-timer.C:
	case <-stop:
	}
	return ""
}

// journalPluginExit records an exit the daemon did not ask for, with the plugin's last output.
func journalPluginExit(rec plugin.Installed, restarts int, last supervisedProc, cause error, stop <-chan struct{}) {
	j := daemonJournal
	if j == nil {
		return
	}
	why := "exit status 0"
	if cause != nil {
		why = cause.Error()
	}
	ver := rec.Version
	if ver == "" {
		ver = rec.Manifest.Version
	}
	f := map[string]string{"restarts": strconv.Itoa(restarts), "plugin_version": ver}
	if t := collectTail(last, stop); t != "" {
		f["stderr_tail"] = t
	}
	c := "plugin:" + rec.ID
	j.Write(errlog.Record{Level: errlog.LevelError, Component: c, Msg: errlog.RedactSecrets("plugin exited: " + why), Fields: f, ErrID: errlog.ErrID(c, "plugin exited", "")})
}

// pluginUserIDs is the uid and gid of the shared trinetra-plugin user.
var pluginUserIDs = func() (int, int, error) {
	u, err := user.Lookup(pluginSystemUser)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}

// unisolatedSpec describes a root daemon's unisolated start: the plugin runs as the shared trinetra-plugin user with no namespaces.
func unisolatedSpec(rec plugin.Installed, binPath, hostSock, tokenPath string) (pluginsandbox.Spec, error) {
	var zero pluginsandbox.Spec
	uid, gid, err := pluginUserIDs()
	if err != nil {
		return zero, err
	}
	if uid == 0 || gid == 0 {
		return zero, fmt.Errorf("the %s user resolves to uid %d gid %d: refusing to run a plugin as root", pluginSystemUser, uid, gid)
	}
	runDir := filepath.Dir(pluginrt.PluginSocketPath(rec.ID))
	dataDir := filepath.Join(pluginDataRoot, rec.ID)
	lim := pluginrt.EffectiveLimits(rec.Granted, rec.GrantedScope)
	return pluginsandbox.Spec{
		ID: rec.ID, BinPath: binPath, DataDir: dataDir, RunDir: runDir, RootDir: filepath.Join(filepath.Dir(runDir), ".jail-root"),
		HostDir: filepath.Dir(hostSock), TokenPath: tokenPath,
		UID: uid, GID: gid, SupGID: gid,
		Limits: lim, RequireCgroup: requireCgroup(isolationInfo{Tier: pluginrt.TierNone}, lim),
		Env: pluginEnv(rec.ID, hostSock, filepath.Join(runDir, plugin.TokenFileName), dataDir),
	}, nil
}

// unisolatedRootCommand prepares the plugin's directories and returns the launcher that drops a root daemon's plugin to the trinetra-plugin user.
func unisolatedRootCommand(rec plugin.Installed, binPath, hostSock, tokenPath string) (*exec.Cmd, pluginsandbox.Spec, error) {
	var zero pluginsandbox.Spec
	s, err := unisolatedSpec(rec, binPath, hostSock, tokenPath)
	if err != nil {
		return nil, zero, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, zero, err
	}
	if err := pluginsandbox.PrepareDirs(s); err != nil {
		return nil, zero, err
	}
	cmd, err := pluginsandbox.CommandUnisolated(self, s)
	return cmd, s, err
}

// jailProc is a jailed plugin process; it removes the jail's host leftovers once the process has exited.
type jailProc struct {
	execProc
	spec  pluginsandbox.Spec
	flush func()
}

// Kill kills the plugin's cgroup and process group before the launcher, so nothing it spawned keeps its output open.
func (p *jailProc) Kill() error {
	pluginsandbox.KillCgroup(p.spec)
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	return p.cmd.Process.Kill()
}

func (p *jailProc) Wait() error {
	err := p.execProc.Wait()
	p.flush()
	pluginsandbox.Cleanup(p.spec)
	return err
}

const (
	pluginLogMaxLine   = 2048
	pluginLogLinesPerS = 50
)

// logLimiter caps how many plugin output lines reach the daemon log per second and summarises the rest.
type logLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	start   time.Time
	n       int
	dropped int
}

// allow reports whether another line may be logged, emitting a one-line summary through log when a window that dropped lines ends.
func (l *logLimiter) allow(log errlog.Logger, prefix string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.start) >= time.Second {
		if l.dropped > 0 {
			log.Infof("%s%d lines dropped", prefix, l.dropped)
		}
		l.start, l.n, l.dropped = now, 0, 0
	}
	if l.n >= pluginLogLinesPerS {
		l.dropped++
		return false
	}
	l.n++
	return true
}

func (l *logLimiter) flush(log errlog.Logger, prefix string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped > 0 {
		log.Infof("%s%d lines dropped", prefix, l.dropped)
		l.dropped = 0
	}
}

// lineLogger writes each complete line it receives through log, with control characters removed, long lines cut and the rate limited.
type lineLogger struct {
	log    errlog.Logger
	prefix string
	lim    *logLimiter
	mu     sync.Mutex
	buf    []byte
}

func sanitizeLogLine(b []byte) string {
	out := make([]rune, 0, len(b))
	for _, r := range string(b) {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			continue
		}
		out = append(out, r)
		if len(out) >= pluginLogMaxLine {
			break
		}
	}
	return string(out)
}

func (l *lineLogger) emit(line []byte) {
	if l.lim == nil || l.lim.allow(l.log, l.prefix) {
		l.log.Infof("%s%s", l.prefix, sanitizeLogLine(line))
	}
}

func (l *lineLogger) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, b...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		l.emit(l.buf[:i])
		l.buf = l.buf[i+1:]
	}
	if len(l.buf) > 64<<10 {
		l.emit(l.buf)
		l.buf = nil
	}
	return len(b), nil
}

// jailCommand prepares the plugin's directories and returns the namespace launcher command.
func jailCommand(rec plugin.Installed, binPath, hostSock, tokenPath string, userNS bool) (*exec.Cmd, pluginsandbox.Spec, error) {
	var zero pluginsandbox.Spec
	self, err := os.Executable()
	if err != nil {
		return nil, zero, err
	}
	uid, gid, supGID := rec.SandboxUID, rec.SandboxUID, 0
	dataDir := filepath.Join(pluginDataRoot, rec.ID)
	if userNS {
		if dataDir, err = unprivilegedPluginDataDir(tokenPath); err != nil {
			return nil, zero, err
		}
		uid, gid = os.Getuid(), os.Getgid()
	} else {
		if rec.SandboxUID == 0 {
			return nil, zero, fmt.Errorf("plugin %s has no sandbox uid", rec.ID)
		}
		g, err := user.LookupGroup(pluginSystemUser)
		if err != nil {
			return nil, zero, err
		}
		if supGID, err = strconv.Atoi(g.Gid); err != nil {
			return nil, zero, err
		}
	}
	has := map[manifest.Permission]bool{}
	for _, p := range rec.Granted {
		has[p] = true
	}
	runDir := filepath.Dir(pluginrt.PluginSocketPath(rec.ID))
	libDir := ""
	if currentPluginDeps != nil {
		libDir = currentPluginDeps.libDir
	}
	info, lim := currentIsolation(currentPluginDeps), pluginrt.EffectiveLimits(rec.Granted, rec.GrantedScope)
	s := pluginsandbox.Spec{
		ID: rec.ID, BinPath: binPath, DataDir: dataDir, RunDir: runDir, RootDir: filepath.Join(filepath.Dir(runDir), ".jail-root"), LibDir: libDir, HostDir: filepath.Dir(hostSock), TokenPath: tokenPath,
		UID: uid, GID: gid, SupGID: supGID, UserNS: userNS,
		Net: has[manifest.PermNetOutbound] || has[manifest.PermNetListen], Listen: has[manifest.PermNetListen], GPU: has[manifest.PermHWGPU],
		Limits: lim, RequireCgroup: requireCgroup(info, lim),
		RequireBindFilter: requireBindFilter(info, userNS, rec.Granted),
		Env:               pluginEnv(rec.ID, hostSock, pluginsandbox.JailTokenPath, dataDir),
	}
	if err := pluginsandbox.PrepareDirs(s); err != nil {
		return nil, zero, err
	}
	cmd, err := pluginsandbox.Command(self, s)
	return cmd, s, err
}

// unprivilegedPluginDataDir creates the data dir next to the plugin's token, private to the daemon user.
func unprivilegedPluginDataDir(tokenPath string) (string, error) {
	dir := filepath.Join(filepath.Dir(tokenPath), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o700)
}

func pluginEnv(id, hostSock, tokenPath, dataDir string) []string {
	return []string{
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
		protocol.EnvPluginID + "=" + id,
		protocol.EnvHostSocket + "=" + hostSock,
		protocol.EnvPluginSocket + "=" + pluginrt.PluginSocketPath(id),
		protocol.EnvTokenFile + "=" + tokenPath,
		protocol.EnvDataDir + "=" + dataDir,
	}
}
