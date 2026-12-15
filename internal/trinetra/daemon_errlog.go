package trinetra

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

const alertDetailMax = 300

var (
	daemonJournal *errlog.Journal
	daemonAlerts  atomic.Pointer[func(Alert)]
)

func startErrorJournal(stateDir string, onWrite func(errlog.Record)) *errlog.Journal {
	host, _ := os.Hostname()
	dir := errlog.Dir(stateDir)
	j := errlog.Open(errlog.Options{Dir: dir, Host: host, Version: version.String(), Stderr: stderr, OnWrite: onWrite})
	errlog.Setup(stderr, j)
	l := errlog.For("daemon")
	if _, err := errlog.AdoptCrashOutput(dir, "trinetra", j, version.String()); err != nil {
		l.Warnf("crash output: adopt failed: %v", err)
	}
	if err := errlog.ArmCrashOutput(dir, "trinetra"); err != nil {
		l.Warnf("crash output: arm failed: %v", err)
	}
	importBrokerErrors(stateDir, j)
	return j
}

func safegoConfig(ctx context.Context) safego.Config {
	return safego.Config{
		Ctx: ctx,
		Report: func(p safego.Panic) {
			errlog.For(p.Component).Panic(p.Value, p.Stack, p.Frame)
		},
		Alert: func(component, title, detail string) {
			if f := daemonAlerts.Load(); f != nil {
				(*f)(componentStoppedAlert(component, title, detail, time.Now()))
			}
		},
		Policies: map[string]safego.Policy{"control": safego.Stop, "fleet:listener": safego.Stop, "plugins:host": safego.Stop},
	}
}

func componentStoppedAlert(component, title, detail string, now time.Time) Alert {
	return Alert{Key: "component." + component + ".stopped", Severity: SevWarning, Kind: "fire", Source: "daemon",
		Title: title, Body: alertDetail(detail), Time: now.Unix()}
}

func alertDetail(s string) string {
	s = errlog.RedactSecrets(s)
	if len(s) <= alertDetailMax {
		return s
	}
	return strings.ToValidUTF8(s[:alertDetailMax], "") + "…"
}

// shutdownOnSignal runs stop after the first signal on term and exits 0, or exits through fatalExit when stop panics.
func shutdownOnSignal(term <-chan os.Signal, j *errlog.Journal, stop func()) {
	defer func() {
		if v := recover(); v != nil {
			code := fatalExit(j, "shutdown", fmt.Errorf("panic during shutdown: %v", v))
			j.Close()
			exitProcess(code)
		}
	}()
	<-term
	stop()
	j.Flush(2 * time.Second)
	exitProcess(0)
}
