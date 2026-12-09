// Command trinetra-plugin-heartbeat is the Trinetra heartbeat plugin: cron, job and backup check-ins.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	minSecretLen = 16
	evalInterval = 10 * time.Second
)

type app struct {
	p   *pluginsdk.Plugin
	eng *Engine
	srv *listener

	mu        sync.Mutex
	publicURL string
	listen    string
	lineErrs  []string
	problem   string
}

func stateDir(getenv func(string) string) string {
	for _, k := range []string{"TRINETRA_PLUGIN_DATA_DIR", "STATE_DIRECTORY"} {
		if v := getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func newApp(dataDir string, now func() time.Time) *app {
	p := pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
	statePath := ""
	if dataDir != "" {
		statePath = filepath.Join(dataDir, "state.json")
	}
	a := &app{p: p, eng: NewEngine(p, now, statePath)}
	a.srv = &listener{handler: NewHandler(a.eng), report: func(state, msg string) { _ = p.ReportStatus(state, msg) }}
	p.HandleValidateConfig(validateConfig)
	p.OnConfig(a.apply)
	p.HandleSlot("checks", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		a.mu.Lock()
		base := baseURL(a.publicURL, a.listen)
		a.mu.Unlock()
		return ChecksPage(a.eng.Rows(), base), nil
	})
	return a
}

func parseLines(lines []string) (checks []Check, errs []string) {
	seen := map[string]int{}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		c, err := ParseCheck(line)
		if err != nil {
			errs = append(errs, fmt.Sprintf("line %d: %v", i+1, err))
			continue
		}
		if first, dup := seen[c.Name]; dup {
			errs = append(errs, fmt.Sprintf("line %d: name %q already used on line %d", i+1, c.Name, first))
			continue
		}
		seen[c.Name] = i + 1
		checks = append(checks, c)
	}
	return checks, errs
}

func joinErrs(errs []string) string {
	const show = 3
	if len(errs) <= show {
		return strings.Join(errs, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(errs[:show], "; "), len(errs)-show)
}

func validListen(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	n, perr := strconv.Atoi(port)
	return err == nil && perr == nil && n >= 0 && n <= 65535
}

func validateConfig(cfg pluginsdk.Config) pluginsdk.FieldErrors {
	errs := pluginsdk.FieldErrors{}
	lines := cfg.Strings("checks")
	_, lerrs := parseLines(lines)
	if len(lines) > maxChecks {
		lerrs = append(lerrs, fmt.Sprintf("at most %d checks", maxChecks))
	}
	if len(lerrs) > 0 {
		errs["checks"] = joinErrs(lerrs)
	}
	if len(cfg.String("token_secret")) < minSecretLen {
		errs["token_secret"] = fmt.Sprintf("required, at least %d characters", minSecretLen)
	}
	if !validListen(cfg.String("listen")) {
		errs["listen"] = "must be host:port, for example 0.0.0.0:9470"
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

func hasPerm(p *pluginsdk.Plugin, want pluginsdk.Permission) bool {
	for _, g := range p.Hello().Granted {
		if g == want {
			return true
		}
	}
	return false
}

func (a *app) apply(cfg pluginsdk.Config) {
	checks, errs := parseLines(cfg.Strings("checks"))
	notRun := 0
	if len(checks) > maxChecks {
		notRun = len(checks) - maxChecks
		checks = checks[:maxChecks]
	}
	listen, secret := cfg.String("listen"), cfg.String("token_secret")
	a.mu.Lock()
	a.publicURL, a.listen, a.lineErrs, a.problem = cfg.String("public_url"), listen, errs, ""
	a.mu.Unlock()

	a.eng.Apply(checks, secret)
	switch {
	case !hasPerm(a.p, pluginsdk.PermNetListen):
		a.srv.stop()
		a.fail("net.listen is not granted, so the plugin cannot receive check-ins")
	case len(secret) < minSecretLen:
		a.srv.stop()
		a.fail(fmt.Sprintf("token_secret is required (at least %d characters); not listening", minSecretLen))
	default:
		if _, err := a.srv.apply(listen); err != nil {
			a.fail("listen " + listen + ": " + err.Error())
		}
	}
	state, msg := a.status(len(checks), notRun)
	_ = a.p.ReportStatus(state, msg)
}

func (a *app) fail(msg string) {
	a.mu.Lock()
	a.problem = msg
	a.mu.Unlock()
}

func (a *app) status(running, notRun int) (state, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.problem != "" {
		return "error", a.problem
	}
	state, msg = "ok", fmt.Sprintf("serving on %s, %d checks", a.srv.boundAddr(), running)
	var notes []string
	if notRun > 0 {
		notes = append(notes, fmt.Sprintf("%d checks not used: the limit is %d", notRun, maxChecks))
	}
	if len(a.lineErrs) > 0 {
		notes = append(notes, joinErrs(a.lineErrs))
	}
	if e := a.eng.SaveError(); e != "" {
		notes = append(notes, "state not saved: "+e)
	}
	if len(notes) > 0 {
		state, msg = "degraded", msg+"; "+strings.Join(notes, "; ")
	}
	return state, msg
}

func (a *app) run(ctx context.Context) error {
	defer a.srv.stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(evalInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.eng.Evaluate()
			}
		}
	}()
	err := a.p.Run(ctx)
	cancel()
	<-done
	return err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir := stateDir(os.Getenv)
	if dir == "" {
		log.Print("no state directory provided: check-in state will not survive a restart")
	}
	if err := newApp(dir, time.Now).run(ctx); err != nil {
		log.Fatal(err)
	}
}
