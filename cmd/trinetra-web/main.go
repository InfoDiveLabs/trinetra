// Command trinetra-web serves the internal/web dashboard as a separate process from the
// trinetra daemon.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/web"
)

// defaultRuntimeDir is where the control socket and token live when systemd or the
// supervisor has not set RUNTIME_DIRECTORY.
const defaultRuntimeDir = "/run/trinetra"

// defaultStateDir is the daemon's default state directory; duplicated for the
// same reason as defaultRuntimeDir.
const defaultStateDir = "/var/lib/trinetra"

// configPath is where `users` reads web.* when the daemon isn't running.
var configPath = "/etc/trinetra/config.json"

const daemonStartWait = 30 * time.Second

// connConfig holds this binary's own settings, resolved from flags and
// environment (resolveConnConfig) before anything is dialed.
type connConfig struct {
	// socketPath is the control socket to dial (control.Dial's path arg).
	socketPath string
	// token is the control-socket auth token, given directly.
	token string
	// tokenFile is read when no token was given directly: the sibling "token" file
	// next to the socket, written 0600 by the daemon.
	tokenFile string
	// stateDir backs web.Deps.StateDir: this plugin's OWN storage (user store, sessions,
	// enrollment tokens).
	stateDir string
	// errorsDir is the daemon's error journal directory, where the crash output goes.
	errorsDir string
}

// resolveConnConfig parses args against a fresh FlagSet and layers environment defaults: an
// explicit flag wins, then TRINETRA_CONTROL_SOCKET/TOKEN (as the supervisor sets them).
func resolveConnConfig(args []string, getenv func(string) string) (connConfig, error) {
	fs := flag.NewFlagSet("trinetra-web", flag.ContinueOnError)
	socket := fs.String("socket", "", "control socket path (default: $TRINETRA_CONTROL_SOCKET, else $SERVERWATCH_CONTROL_SOCKET, else $RUNTIME_DIRECTORY/control.sock, else /run/trinetra/control.sock)")
	token := fs.String("token", "", "control socket auth token (default: $TRINETRA_CONTROL_TOKEN, else $SERVERWATCH_CONTROL_TOKEN, else read from -token-file)")
	tokenFile := fs.String("token-file", "", "path to a file containing the control socket auth token (default: sibling \"token\" file next to the socket)")
	stateDir := fs.String("state-dir", "", "web UI state directory, e.g. sessions.json (default: /var/lib/trinetra)")
	if err := fs.Parse(args); err != nil {
		return connConfig{}, err
	}

	runtimeDir := getenv("RUNTIME_DIRECTORY")
	if runtimeDir == "" {
		runtimeDir = defaultRuntimeDir
	}

	cc := connConfig{
		socketPath: *socket,
		token:      *token,
		tokenFile:  *tokenFile,
		stateDir:   *stateDir,
	}
	if cc.socketPath == "" {
		cc.socketPath = getenv("TRINETRA_CONTROL_SOCKET")
	}
	if cc.socketPath == "" {
		cc.socketPath = getenv("SERVERWATCH_CONTROL_SOCKET")
	}
	if cc.socketPath == "" {
		cc.socketPath = filepath.Join(runtimeDir, "control.sock")
	}
	if cc.token == "" {
		cc.token = getenv("TRINETRA_CONTROL_TOKEN")
	}
	if cc.token == "" {
		cc.token = getenv("SERVERWATCH_CONTROL_TOKEN")
	}
	if cc.tokenFile == "" {
		cc.tokenFile = filepath.Join(runtimeDir, "token")
	}
	// Only read tokenFile when no token was given.
	if cc.token == "" {
		if b, err := os.ReadFile(cc.tokenFile); err == nil {
			cc.token = string(bytesTrimNewline(b))
		}
	}
	if cc.stateDir == "" {
		cc.stateDir = defaultStateDir
	}
	if d := getenv("TRINETRA_ERRORS_DIR"); d != "" {
		cc.errorsDir = filepath.Clean(d)
	}
	if cc.errorsDir == "" {
		cc.errorsDir = errlog.Dir(cc.stateDir)
	}
	return cc, nil
}

// adaptLiveEvent is the only place core.Event becomes web.LiveEvent: internal/web
// never imports internal/core, so the field copy happens here.
func adaptLiveEvent(ev core.Event) web.LiveEvent {
	return web.LiveEvent{
		Kind:     ev.Kind,
		Severity: ev.Severity,
		Source:   ev.Source,
		Title:    ev.Title,
		Time:     ev.Time,
	}
}

// bytesTrimNewline trims one trailing newline (and preceding CR) from a token
// file; writeTokenFile writes none, but a hand-edited file often has one.
func bytesTrimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// buildDeps assembles web.Deps around client.
func buildDeps(client *control.Client, cc connConfig) web.Deps {
	cfg := lastGoodConfig(client.Config)

	deps := web.Deps{
		Plugins: func() plugin.Manager { return client.Plugins() },
		Cfg:     cfg,
		// Reload is the /public page's save path; ApplyConfig is the same
		// validate-persist-apply write that client.Config reads back.
		Reload: client.ApplyConfig,
		API:    client,
		// client.Events already has web.EventsStore's signature, so it is passed directly.
		Events: client,
		Snapshot: func() web.DashboardView {
			v, err := client.Snapshot()
			if err != nil {
				return web.DashboardView{}
			}
			return v
		},
		StateDir:    cc.stateDir,
		TestChannel: client.TestChannel,
		// ValidateChannel dry-runs buildNotifier against the daemon's live config over the
		// socket.
		ValidateChannel: func(cc config.ChannelConfig, _ *config.Config) error {
			return client.ValidateChannel(cc)
		},
		// Subscribe wires web.Deps' live-push seam to client.Subscribe, adapting each core.Event
		// into a web.LiveEvent.
		Subscribe: func(ctx context.Context) (<-chan web.LiveEvent, error) {
			ch, err := client.Subscribe(ctx)
			if err != nil {
				return nil, err
			}
			out := make(chan web.LiveEvent)
			safego.Once("web", func(context.Context) {
				defer close(out)
				for ev := range ch {
					select {
					case out <- adaptLiveEvent(ev):
					case <-ctx.Done():
						return
					}
				}
			})
			return out, nil
		},
		// Fleet/NodeAPI: client.Fleet is always unrouted (Fleet.* calls run against the master
		// regardless of node scope, see internal/control's Client.Fleet doc).
		Fleet:      client.Fleet,
		StatusPage: client.StatusPage,
		Errors:     client.Errors,
		NodeAPI: func(id string) core.API {
			return client.ForNode(id)
		},
	}
	c := cfg()
	deps.Enabled = c.Web.Enabled
	deps.Listen = c.Web.Listen
	return deps
}

// lastGoodConfig returns the daemon's config, or the last one read
// successfully when a read fails, so a restarting daemon never makes the
// settings pages show (and save) built-in defaults. Each call gets a copy.
func lastGoodConfig(fetch func() (*config.Config, error)) func() *config.Config {
	var mu sync.Mutex
	var last []byte
	return func() *config.Config {
		c, err := fetch()
		mu.Lock()
		defer mu.Unlock()
		if err == nil && c != nil {
			if b, jerr := json.Marshal(c); jerr == nil {
				last = b
			}
			return c
		}
		if last != nil {
			var cp config.Config
			if json.Unmarshal(last, &cp) == nil {
				return &cp
			}
		}
		return config.Default()
	}
}

// checkErrorsDir refuses a relative crash directory or an existing one that is not private.
func checkErrorsDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("errors dir %q is not absolute", dir)
	}
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("%s: mode %#o, want 0700", dir, perm)
	}
	return nil
}

var initSafego sync.Once

// startLogging makes stderr plus the daemon's journal the log destination and puts goroutines under safego.
func startLogging(stderr io.Writer, report func([]core.ErrorRecord) error) *web.Forwarder {
	fwd := web.NewForwarder(report)
	errlog.Install(web.NewForwardHandler(stderr, fwd))
	initSafego.Do(func() {
		safego.Init(safego.Config{Report: func(p safego.Panic) {
			errlog.For("web").Panic(p.Value, p.Stack, p.Frame)
		}})
	})
	return fwd
}

func run(args []string, getenv func(string) string, stderr *os.File) int {
	return runTo(args, getenv, os.Stdout, stderr)
}

func runTo(args []string, getenv func(string) string, stdout io.Writer, stderr *os.File) int {
	for i, a := range args {
		if a == "users" {
			return runUsers(args[:i], args[i+1:], getenv, stdout, stderr)
		}
	}
	cc, err := resolveConnConfig(args, getenv)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(stderr, "trinetra-web:", err)
		return 2
	}

	armErr := checkErrorsDir(cc.errorsDir)
	if armErr == nil {
		armErr = errlog.ArmCrashOutput(cc.errorsDir, "trinetra-web")
	}

	token := func() (string, error) {
		again, err := resolveConnConfig(args, getenv)
		return again.token, err
	}
	client, err := control.DialWait(cc.socketPath, token, daemonStartWait, func() {
		fmt.Fprintln(stderr, "trinetra-web: waiting for the trinetra daemon to start...")
	})
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-web: dialing control socket %s: %v\n", cc.socketPath, err)
		return 1
	}
	defer client.Close()
	client.SetTokenSource(token)

	fwd := startLogging(stderr, client.Errors().Report)
	defer fwd.Close()
	if armErr != nil {
		errlog.For("web").Warnf("web: crash output: arm failed: %v", armErr)
	}

	deps := buildDeps(client, cc)
	stop, err := web.Start(deps)
	if err != nil {
		fmt.Fprintln(stderr, "trinetra-web: starting web server:", err)
		return 1
	}
	defer stop()

	if !deps.Enabled {
		fmt.Fprintln(stderr, "trinetra-web: web.enabled is false in the daemon's config; nothing to serve, exiting")
		return 0
	}

	fmt.Fprintf(stderr, "trinetra-web: serving on %s (control socket %s)\n", deps.Listen, cc.socketPath)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	return 0
}

// runUsers serves `trinetra-web [flags] users …`. web.* comes from the daemon when it is
// reachable, else from config.json, so it works with the daemon stopped.
func runUsers(flags, args []string, getenv func(string) string, stdout io.Writer, stderr *os.File) int {
	cc, err := resolveConnConfig(flags, getenv)
	if err != nil {
		fmt.Fprintln(stderr, "trinetra-web:", err)
		return 2
	}
	var cfg *config.Config
	if client, err := control.Dial(cc.socketPath, cc.token); err == nil {
		cfg, _ = client.Config()
		client.Close()
	}
	if cfg == nil {
		if c, err := config.Load(configPath); err == nil {
			cfg = c
		} else {
			cfg = config.Default()
		}
	}
	actor := "cli"
	if u := getenv("SUDO_USER"); u != "" {
		actor = "cli:" + u
	} else if u := getenv("USER"); u != "" {
		actor = "cli:" + u
	}
	return web.RunUsersCommand(args, cc.stateDir, cfg, actor, stdout, stderr)
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}
