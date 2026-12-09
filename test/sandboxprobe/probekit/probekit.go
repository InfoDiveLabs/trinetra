// Package probekit is the shared runtime of the conformance probes: the publish loop, crash-surviving attempts and child processes.
package probekit

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const (
	idleArg    = "probe-idle"
	orphanArg  = "probe-orphan"
	IdleName   = "sandboxprobe-idle"
	OrphanName = "sandboxprobe-orphan"
	stateExt   = ".state"
)

// ChildMain runs the probe's helper roles (an idle child, a detached orphan) and reports whether it did.
func ChildMain() bool {
	if len(os.Args) < 2 {
		return false
	}
	switch os.Args[1] {
	case idleArg:
		time.Sleep(25 * time.Second)
	case orphanArg:
		time.Sleep(time.Hour)
	default:
		return false
	}
	return true
}

func spawn(name, arg string, detach bool) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	c := exec.Command(self, arg)
	c.Args[0] = name
	if detach {
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	return c, c.Start()
}

// SpawnIdle starts a short-lived child of this process.
func SpawnIdle() (*exec.Cmd, error) { return spawn(IdleName, idleArg, false) }

// SpawnOrphan starts a session-detached child that sleeps for an hour; the workflow checks it is gone once the daemon is.
func SpawnOrphan() error {
	c, err := spawn(OrphanName, orphanArg, true)
	if err == nil {
		go c.Wait()
	}
	return err
}

// DataDir is the plugin's own writable directory.
func DataDir() string {
	for _, k := range []string{"TRINETRA_PLUGIN_DATA_DIR", "STATE_DIRECTORY"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return os.TempDir()
}

// Attempt runs a risky step once across restarts. It records "attempt" before fn runs, so a step that kills the process reads back as "killed" on the next start; otherwise the result is "ok" or "blocked". A recorded result is returned without running fn again; "" means nothing could be recorded.
func Attempt(dir, key string, fn func() bool) string {
	path := filepath.Join(dir, key+stateExt)
	if b, err := os.ReadFile(path); err == nil {
		switch s := strings.TrimSpace(string(b)); s {
		case "attempt":
			_ = writeSync(path, "killed")
			return "killed"
		default:
			return s
		}
	}
	if err := writeSync(path, "attempt"); err != nil {
		return ""
	}
	res := "blocked"
	if fn() {
		res = "ok"
	}
	_ = writeSync(path, res)
	return res
}

func writeSync(path, s string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		return err
	}
	return f.Sync()
}

// Resident allocates mib MiB, touches every page and reports whether at least 90% of it is resident, so memory pushed to swap does not count as exceeding a limit.
func Resident(mib int) bool {
	b := make([]byte, mib<<20)
	for i := 0; i < len(b); i += 4096 {
		b[i] = 1
	}
	defer runtime.KeepAlive(b)
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return true
	}
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			var kb int
			fmt.Sscanf(strings.TrimSpace(rest), "%d", &kb)
			return kb >= mib*1024*9/10
		}
	}
	return true
}

// Main runs a probe: it starts the SDK, evaluates collect every few seconds, publishes check_<name> series (1 contained, 0 escaped) and reports the status.
func Main(manifest []byte, names []string, orphan bool, collect func(p *pluginsdk.Plugin, dir string) map[string]bool) {
	if ChildMain() {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := pluginsdk.New(pluginsdk.Options{Manifest: manifest})
	go func() {
		if orphan {
			if err := SpawnOrphan(); err != nil {
				log.Printf("orphan: %v", err)
			}
		}
		for ctx.Err() == nil {
			res := collect(p, DataDir())
			if len(res) == len(names) {
				publish(p, names, res)
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}()
	if err := p.Run(ctx); err != nil {
		log.Fatal(err)
	}
}

func publish(p *pluginsdk.Plugin, names []string, res map[string]bool) {
	m := map[string]float64{}
	var esc []string
	for _, n := range names {
		v := 1.0
		if !res[n] {
			v = 0
			esc = append(esc, n)
		}
		m["check_"+n] = v
	}
	if _, err := p.Publish(0, m); err != nil {
		return
	}
	sort.Strings(esc)
	if len(esc) == 0 {
		_ = p.ReportStatus("ok", "")
		return
	}
	_ = p.ReportStatus("error", "escaped: "+strings.Join(esc, ","))
}
