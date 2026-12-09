package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	envWatchDir = "TRINETRA_PLUGIN_WATCH_DIR"
	envWatchSDK = "TRINETRA_PLUGIN_WATCH_SDK"

	manifestChanged = "plugin.json changed: permissions may have changed; run again"
	defaultGrace    = 5 * time.Second
)

type proc interface {
	Signal(os.Signal) error
	Kill() error
	Done() <-chan error
}

// supervisor keeps one child running and replaces it when a rebuild succeeds.
type supervisor struct {
	build func() error
	start func() (proc, error)
	scan  func() (string, error)
	tick  <-chan time.Time
	out   io.Writer
	sigs  <-chan os.Signal
	grace time.Duration
}

func (s *supervisor) stop(p proc) {
	_ = p.Signal(syscall.SIGTERM)
	grace := s.grace
	if grace == 0 {
		grace = defaultGrace
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-p.Done():
	case <-t.C:
		_ = p.Kill()
		<-p.Done()
	}
}

func manifestLine(sig string) string {
	for _, l := range strings.Split(sig, "\n") {
		if strings.HasPrefix(l, "plugin.json\t") {
			return l
		}
	}
	return ""
}

func (s *supervisor) run() int {
	last, err := s.scan()
	if err != nil {
		fmt.Fprintf(s.out, "watch: %v\n", err)
		return 1
	}
	cur, err := s.start()
	if err != nil {
		fmt.Fprintf(s.out, "watch: start: %v\n", err)
		return 1
	}
	var done <-chan error
	done = cur.Done()
	lastScanErr := ""
	for {
		select {
		case sg := <-s.sigs:
			if cur != nil {
				_ = cur.Signal(sg)
				s.waitExit(cur)
			}
			return 0
		case err := <-done:
			cur, done = nil, nil
			if err == nil {
				return 0
			}
			fmt.Fprintf(s.out, "plugin exited: %v; waiting for changes\n", err)
		case <-s.tick:
			sig, err := s.scan()
			if err != nil {
				if msg := err.Error(); msg != lastScanErr {
					fmt.Fprintf(s.out, "watch: %v\n", err)
					lastScanErr = msg
				}
				continue
			}
			lastScanErr = ""
			if sig == last {
				continue
			}
			if manifestLine(sig) != manifestLine(last) {
				if cur != nil {
					s.stop(cur)
				}
				fmt.Fprintln(s.out, manifestChanged)
				return 3
			}
			last = sig
			if err := s.build(); err != nil {
				fmt.Fprintf(s.out, "rebuild failed; keeping the running plugin: %v\n", err)
				continue
			}
			if cur != nil {
				s.stop(cur)
			}
			if cur, err = s.start(); err != nil {
				fmt.Fprintf(s.out, "watch: start: %v\n", err)
				cur, done = nil, nil
				continue
			}
			done = cur.Done()
			fmt.Fprintln(s.out, "plugin restarted")
		}
	}
}

func (s *supervisor) waitExit(p proc) {
	grace := s.grace
	if grace == 0 {
		grace = defaultGrace
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-p.Done():
	case <-t.C:
		_ = p.Kill()
		<-p.Done()
	}
}

// scanFiles lists size and mtime of every file the source digest covers.
func scanFiles(dir string) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != dir && plugincheck.SkipSourceDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !plugincheck.SourceFile(rel) {
			return nil
		}
		if rel == "plugin.json" {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			lines = append(lines, fmt.Sprintf("plugin.json\t%x", sha256.Sum256(b)))
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		lines = append(lines, rel+"\t"+strconv.FormatInt(info.Size(), 10)+"\t"+strconv.FormatInt(info.ModTime().UnixNano(), 10))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

type osProc struct {
	cmd  *exec.Cmd
	done chan error
}

var procStart = startProc

func startProc(bin string) (proc, error) {
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &osProc{cmd: cmd, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	return p, nil
}

func (p *osProc) Signal(s os.Signal) error { return p.cmd.Process.Signal(s) }
func (p *osProc) Kill() error              { return p.cmd.Process.Kill() }
func (p *osProc) Done() <-chan error       { return p.done }

// maybeSupervise runs the supervisor when this binary was started by a watching dev session.
func maybeSupervise(stderr io.Writer) (int, bool) {
	dir, id := os.Getenv(envWatchDir), os.Getenv(protocol.EnvPluginID)
	if dir == "" || id == "" {
		return 0, false
	}
	if !manifest.IDPattern.MatchString(id) {
		fmt.Fprintf(stderr, "trinetra-plugin: plugin id %q is not valid\n", safeID(id))
		return 1, true
	}
	sdk := os.Getenv(envWatchSDK)
	distDir := filepath.Join(dir, "dist", id)
	bin := filepath.Join(distDir, "bin", runtime.GOOS+"-"+runtime.GOARCH, manifest.BinaryName(id))
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	s := &supervisor{
		build: func() error { return rebuild(dir, sdk, distDir, bin) },
		start: func() (proc, error) { return procStart(bin) },
		scan:  func() (string, error) { return scanFiles(dir) },
		tick:  tk.C,
		out:   stderr,
		sigs:  sigs,
	}
	return s.run(), true
}

// rebuild builds the plugin next to bin and replaces bin only when the build succeeds.
func rebuild(dir, sdk, distDir, bin string) error {
	w, err := prepare(dir, sdk, io.Discard)
	if err != nil {
		return err
	}
	defer w.cleanup()
	next := bin + ".next"
	defer os.Remove(next)
	env := append(append([]string{}, w.env...), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	var out bytes.Buffer
	if err := goCmd(w.dir, env, &out, &out, "build", "-trimpath", "-buildvcs=false", "-o", next, "."); err != nil {
		if msg := strings.TrimSpace(out.String()); msg != "" {
			return errors.New(msg)
		}
		return err
	}
	if err := os.Rename(next, bin); err != nil {
		return err
	}
	return copyAssets(w.dir, distDir)
}
